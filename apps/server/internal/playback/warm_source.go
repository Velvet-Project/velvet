package playback

import (
	"context"
	"os"
	"runtime"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// There is one speculative Ceph slot. Keep only one replacement, even if
// the current kernel read cannot be interrupted. A resume arriving during
// a detail read upgrades its position without starting another index read.
type sourceIntent struct {
	owner, blob string
	position    atomic.Int64
	sampled     bool // protected by sourceWarmups.mu
	cancel      context.CancelFunc
	run         func(context.Context, *sourceIntent)
}

type sourceWarmups struct {
	mu               sync.Mutex
	current, pending *sourceIntent
	lastBlob         string
	lastPosition     int64
	lastUntil        time.Time
}

func (w *sourceWarmups) schedule(ctx context.Context, next *sourceIntent) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	if w.current != nil {
		if w.current.blob == next.blob && w.current.owner == next.owner && w.pending == nil {
			if pos := next.position.Load(); pos > 0 && pos != w.current.position.Load() {
				// Once the read has selected a byte range, changing its
				// position would only mark the new range warm in the cooldown.
				if w.current.sampled {
					w.pending = next
				} else {
					w.current.position.Store(pos)
				}
			}
			return
		}
		if w.pending != nil && w.pending.owner != next.owner {
			return
		}
		if w.pending != nil && w.pending.blob == next.blob && next.position.Load() == 0 {
			return
		}
		w.pending = next
		if w.current.owner == next.owner {
			w.current.cancel()
		}
		return
	}
	if next.blob == w.lastBlob && (next.position.Load() == 0 || next.position.Load() == w.lastPosition) && time.Now().Before(w.lastUntil) {
		return
	}
	w.startLocked(ctx, next)
}

func (w *sourceWarmups) sample(item *sourceIntent) int64 {
	w.mu.Lock()
	defer w.mu.Unlock()
	item.sampled = true
	return item.position.Load()
}

func (w *sourceWarmups) startLocked(ctx context.Context, item *sourceIntent) {
	work, cancel := context.WithTimeout(ctx, 4*time.Second)
	item.cancel = cancel
	w.current = item
	go func() {
		defer cancel()
		item.run(work, item)
		w.mu.Lock()
		defer w.mu.Unlock()
		w.current = nil
		w.lastBlob, w.lastPosition, w.lastUntil = item.blob, item.position.Load(), time.Now().Add(time.Second)
		if next := w.pending; next != nil {
			w.pending = nil
			if ctx.Err() == nil {
				w.startLocked(ctx, next)
			}
		}
	}()
}

// A different choice by the same viewer makes older speculative work stale.
func (w *sourceWarmups) prioritize(owner, blob string) {
	if owner == "" {
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pending != nil && w.pending.owner == owner {
		w.pending = nil
	}
	if w.current != nil && w.current.owner == owner && w.current.blob != blob {
		w.current.cancel()
	}
}

// WarmPlaybackSource runs only after an authenticated detail or resume read.
// No playback session, transcode, or extra catalog graph fetch is required.
func (service *Service) WarmPlaybackSource(graph storage.CanonicalSceneGraph, owner string, position int64) {
	if runtime.GOOS != "linux" || !service.vod || owner == "" {
		return
	}
	delivery, ok := service.delivery.(*DeliveryService)
	locator, found := service.catalog.(sourceLocator)
	if !ok || !found || !delivery.config.VOD {
		return
	}
	blob, location, digest, bitrate := warmPlaybackLocation(graph, position > 0)
	if blob == "" {
		return
	}
	library := graph.Scene.LibraryID
	item := &sourceIntent{owner: owner, blob: blob}
	item.position.Store(position)
	item.run = func(ctx context.Context, intent *sourceIntent) {
		locations, err := locator.PlaybackSourceLocations(ctx, library, blob, location)
		if err != nil || len(locations) == 0 || ctx.Err() != nil {
			return
		}
		path, info, err := playbackInputInfo(locations[0])
		if err != nil || ctx.Err() != nil {
			return
		}
		hinted := time.Now()
		sourceroot.HintCephPlayback(ctx, path, info, true, func(f *os.File) {
			prefix := coldPrefix(info.Size(), bitrate, intent.position.Load())
			delivery.hintPlaybackStart(ctx, f, info, func() int64 { return delivery.warmSources.sample(intent) }, segmentMS, prefix, "", digest, hinted, false)
		})
	}
	delivery.warmSources.schedule(delivery.ctx, item)
}

// Skip ambiguous sources until the player selects its rendition.
func warmPlaybackLocation(graph storage.CanonicalSceneGraph, resuming bool) (blob, location, digest string, bitrate int64) {
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			p := presentation.Presentation
			immersive := transcode.ImmersivePresentation(p.Kind, p.Projection, p.StereoLayout)
			for _, r := range presentation.Renditions {
				if !resuming && !immersive && r.Rendition.Width < 1920 && (r.Rendition.Width <= 0 || r.Rendition.Height <= r.Rendition.Width) {
					continue
				}
				if r.Rendition.BlobID == "" {
					continue
				}
				for _, l := range r.Availability.AvailableLocations {
					if l.Available && l.SourceEnabled && l.SourceKind == storage.LibrarySourceKindFilesystem {
						if blob != "" && blob != r.Rendition.BlobID {
							return "", "", "", 0
						}
						blob, location, digest, bitrate = r.Rendition.BlobID, l.ID, r.Availability.SHA256, r.Rendition.Bitrate
						break
					}
				}
			}
		}
	}
	return blob, location, digest, bitrate
}

// Overlap a queued viewer's first source open and resume hint with the
// encoder wait. Bound path resolution too, since a stalled mount can block
// before the Ceph hint worker gets control. Never wait for the result.
func (s *DeliveryService) warmQueuedStart(ctx context.Context, work storage.PlaybackSessionWork, stepMS int64) <-chan os.FileInfo {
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
		sourceroot.HintCephPlayback(ctx, path, info, false, func(f *os.File) {
			prefix := coldPrefix(info.Size(), work.Session.Bitrate, work.Session.StartPositionMS)
			if s.hintPlaybackStart(ctx, f, info, func() int64 { return work.Session.StartPositionMS }, stepMS, prefix, work.Session.ID, work.SourceSHA256, hinted, false) {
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
