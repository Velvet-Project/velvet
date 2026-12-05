package playback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A session that copies its video (direct, remux, or a transcode of audio
// only) can start later too. Copied video can only start on a keyframe, so
// the planner finds the source keyframe at or before the requested position
// and the session starts there: gap segments cover 0 to it, as for an
// offset transcode. The packager seeks its input to that keyframe and keeps
// scene time (-copyts -start_at_zero), so its fragments carry the decode
// times of a package from 0.

const (
	// ReasonOffsetCopyUnseekable: the source's container has no index to
	// seek copied video by (MPEG-TS, MPEG-PS), so the session starts at 0.
	ReasonOffsetCopyUnseekable = "offset_start_unseekable_container"
	// ReasonOffsetCopyKeyframeUnknown: the keyframe before the start could
	// not be read, so the session starts at 0.
	ReasonOffsetCopyKeyframeUnknown = "offset_start_keyframe_unknown"
)

// keyframeProbeTimeout bounds the planner's keyframe lookup.
const keyframeProbeTimeout = 10 * time.Second

var errUnseekableSource = errors.New("playback source container is not seekable")

// sourceLocator is the optional catalog side of a copied start.
type sourceLocator interface {
	PlaybackSourceLocations(ctx context.Context, libraryID, blobID, preferredLocationID string) (
		[]storage.PlaybackLocation, error)
}

// keyframeFinder is the optional delivery side of a copied start.
type keyframeFinder interface {
	KeyframeAtOrBefore(ctx context.Context, locations []storage.PlaybackLocation, positionMS int64) (int64, error)
}

// copyIndexFinder is the optional delivery side of an on-demand copy.
type copyIndexFinder interface {
	CopyKeyframeIndex(ctx context.Context, locations []storage.PlaybackLocation, durationMS int64) bool
}

// The server's catalog and delivery take part in copied starts.
var (
	_ sourceLocator   = (*storage.Database)(nil)
	_ keyframeFinder  = (*DeliveryService)(nil)
	_ copyIndexFinder = (*DeliveryService)(nil)
)

// copyVODReady reports whether a copied-video session will be on demand: a
// seekable source whose keyframe index is known now.
func (service *Service) copyVODReady(ctx context.Context, libraryID string, selected candidate) bool {
	locator, ok := service.catalog.(sourceLocator)
	finder, found := service.delivery.(copyIndexFinder)
	if !ok || !found || !copyStartSeekable(selected.rendition.Container) {
		return false
	}
	locations, err := locator.PlaybackSourceLocations(ctx, libraryID, selected.rendition.BlobID, selected.location.ID)
	return err == nil && len(locations) > 0 &&
		finder.CopyKeyframeIndex(ctx, locations, selected.streams.ExpectedDurationMS)
}

// unseekableContainers are FFmpeg format names without a seek index.
var unseekableContainers = map[string]bool{"mpegts": true, "mpeg": true, "mpegvideo": true}

// copyStartSeekable reports whether copied video from container can start later.
func copyStartSeekable(container string) bool {
	for name := range strings.SplitSeq(strings.ToLower(container), ",") {
		if unseekableContainers[strings.TrimSpace(name)] {
			return false
		}
	}
	return true
}

// copyStartPosition is where a copied-video session for requestMS starts:
// the source keyframe at or before it (never within the last two segments
// of a known duration), or 0 with a reason.
func (service *Service) copyStartPosition(ctx context.Context, libraryID string, selected candidate,
	requestMS int64) (int64, string) {
	if durationMS := selected.rendition.DurationMS; durationMS > 0 {
		requestMS = min(requestMS, durationMS-2*segmentMS)
	}
	if requestMS <= 0 {
		return 0, ""
	}
	if !copyStartSeekable(selected.rendition.Container) {
		return 0, ReasonOffsetCopyUnseekable
	}
	locator, ok := service.catalog.(sourceLocator)
	finder, found := service.delivery.(keyframeFinder)
	if !ok || !found {
		return 0, ReasonOffsetCopyKeyframeUnknown
	}
	locations, err := locator.PlaybackSourceLocations(ctx, libraryID, selected.rendition.BlobID, selected.location.ID)
	if err != nil || len(locations) == 0 {
		return 0, ReasonOffsetCopyKeyframeUnknown
	}
	keyframeMS, err := finder.KeyframeAtOrBefore(ctx, locations, requestMS)
	if errors.Is(err, errUnseekableSource) {
		return 0, ReasonOffsetCopyUnseekable
	}
	if err != nil || keyframeMS < 0 || keyframeMS > requestMS {
		return 0, ReasonOffsetCopyKeyframeUnknown
	}
	return keyframeMS, ""
}

// KeyframeAtOrBefore is the scene time (ms, rounded down) of the first
// video keyframe FFmpeg's input seek to positionMS lands on, read from the
// first usable location.
func (service *DeliveryService) KeyframeAtOrBefore(ctx context.Context, locations []storage.PlaybackLocation,
	positionMS int64) (int64, error) {
	var lastErr error = errors.New("no playback location")
	for _, location := range locations {
		input, err := securePlaybackInput(location)
		if err != nil {
			lastErr = err
			continue
		}
		if vodUnseekable[strings.ToLower(filepath.Ext(input))] {
			return 0, errUnseekableSource
		}
		keyframe, err := service.probeKeyframe(ctx, input, positionMS)
		if err == nil {
			return keyframe, nil
		}
		lastErr = err
	}
	return 0, lastErr
}

// probeKeyframe reads the first video packet after an input seek, as
// FFmpeg's -ss does (relative to the file's start time).
func (service *DeliveryService) probeKeyframe(ctx context.Context, input string, positionMS int64) (int64, error) {
	ctx, cancel := context.WithTimeout(ctx, keyframeProbeTimeout)
	defer cancel()
	read := func(seekSeconds float64) (keyframe, start float64, err error) {
		output, err := mediaexec.FFprobe(ctx, service.config.FFprobePath, "-v", "error", "-select_streams", "v:0",
			"-read_intervals", strconv.FormatFloat(seekSeconds, 'f', 6, 64)+"%+#1",
			"-show_entries", "packet=pts_time,flags:format=start_time", "-of", "json", input).Output()
		if err != nil {
			return 0, 0, fmt.Errorf("probe playback keyframe: %w", err)
		}
		var document struct {
			Packets []struct {
				PTS   string `json:"pts_time"`
				Flags string `json:"flags"`
			} `json:"packets"`
			Format struct {
				StartTime string `json:"start_time"`
			} `json:"format"`
		}
		if err := json.Unmarshal(output, &document); err != nil || len(document.Packets) == 0 ||
			!strings.HasPrefix(document.Packets[0].Flags, "K") {
			return 0, 0, errors.New("playback keyframe probe found no keyframe")
		}
		keyframe, err = strconv.ParseFloat(document.Packets[0].PTS, 64)
		if err != nil || math.IsNaN(keyframe) || math.IsInf(keyframe, 0) {
			return 0, 0, errors.New("playback keyframe time is invalid")
		}
		start, _ = strconv.ParseFloat(document.Format.StartTime, 64)
		if math.IsNaN(start) || math.IsInf(start, 0) {
			start = 0
		}
		return keyframe, start, nil
	}
	position := float64(positionMS) / 1000
	keyframe, start, err := read(position)
	if err == nil && start != 0 {
		// ffprobe seeks to absolute times; FFmpeg's -ss is from the start time.
		keyframe, start, err = read(position + start)
	}
	if err != nil {
		return 0, err
	}
	micros := int64(math.Round((keyframe - start) * 1e6))
	if micros < 0 {
		return 0, errors.New("playback keyframe precedes the source start")
	}
	return micros / 1000, nil
}

// copySeekSeconds is the -ss of a copied start: just past the keyframe's
// rounded-down millisecond, so the seek lands on that keyframe.
func copySeekSeconds(startMS int64) string {
	return startSeconds(startMS + 1)
}

// copiesVideo reports whether streams copy their video.
func copiesVideo(streams transcode.Plan) bool {
	return streams.Video.Action == transcode.ActionCopy
}
