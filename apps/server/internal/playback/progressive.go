package playback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type progressiveDeliveryRepository interface {
	PublishPlaybackResources(context.Context, string, []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error)
}

// Each viewer has its own publisher. Resource IDs remain stable while
// playlist storage revisions are immutable, making file + catalog publication safe.
type packagePublisher struct {
	service          *DeliveryService
	repository       progressiveDeliveryRepository
	session          storage.PlaybackSession
	raw, destination string
	names            map[string]namedPlaybackResource
	checksums        map[string]string
	iframes          *iframeIndex
	chapters         []byte
	chaptersRead     bool
	published        map[string]string
	timed            []storage.CreatePlaybackResourceParams
	last             string
	started          bool
	input            string
	sourceInfo       os.FileInfo
	broadcast        *packageFlight
	// slot is the delivery's encoder slot, let go while an on-demand run
	// waits for its viewers.
	slot *encoderSlot
	// opening is a stream copy's start slot, let go at its first publication.
	opening *encoderSlot
	// encodeCtx is the producer's context: a check of the encode's own
	// output runs on it, never on a viewer's, so a viewer leaving mid-check
	// is not an encode failure.
	encodeCtx context.Context
	// held is a first playlist whose check waits for one more segment.
	held string
	// joining is a viewer joining an encode another viewer already received:
	// the playlist was validated, so it never runs the first-fragment
	// rules and never writes encoder memory.
	joining bool
	// progress is the current attempt's own progress: complete
	// segments in its stage, published or not (a held first publication
	// still counts), and when the first appeared. A first-output stall check
	// must read it, never started. It is one snapshot under progressMu, and
	// an attempt reset starts it again.
	progressMu sync.Mutex
	progress   producerProgress
	// cached is set while raw is a complete cached package (cached_publish.go).
	cached bool
	// vod, when set, publishes the on-demand package (vod.go); vodLines is
	// this viewer's static media playlist.
	vod      *vodRunner
	vodLines []string
}

// producerProgress is a coherent snapshot: a count is never seen without
// its first- and last-segment times.
type producerProgress struct {
	segments    int64
	first, last time.Time
}

// producerSnapshot is the current attempt's progress, last segment
// included: a first-output stall check reads it while nothing is published.
func (p *packagePublisher) producerSnapshot() producerProgress {
	p.progressMu.Lock()
	defer p.progressMu.Unlock()
	return p.progress
}

// ProducerProgress reports how many complete segments the current attempt
// has written to its stage and when the first one appeared (zero before),
// whether or not any was published yet.
func (p *packagePublisher) ProducerProgress() (int64, time.Time) {
	p.progressMu.Lock()
	defer p.progressMu.Unlock()
	return p.progress.segments, p.progress.first
}

// noteProducerProgress counts the complete segments the stage's playlist
// lists.
func (p *packagePublisher) noteProducerProgress() {
	playlist := filepath.Join(p.raw, "media.m3u8")
	if p.vod != nil {
		dir := p.vod.runDir()
		if dir == "" {
			return
		}
		playlist = filepath.Join(dir, "media.m3u8")
	}
	body, err := os.ReadFile(playlist)
	if err != nil {
		return
	}
	segments := int64(strings.Count(string(body), "#EXTINF:"))
	p.progressMu.Lock()
	defer p.progressMu.Unlock()
	if segments > p.progress.segments {
		now := time.Now()
		if p.progress.segments == 0 {
			p.progress.first = now
			if p.service != nil {
				p.service.config.Startup.detail(p.session.ID, "session_to_first_playlist_ms", nil)
			}
		}
		p.progress.segments, p.progress.last = segments, now
	}
}

func newPackagePublisher(service *DeliveryService, work storage.PlaybackSessionWork, raw string) *packagePublisher {
	repository, ok := service.repository.(progressiveDeliveryRepository)
	if !ok {
		return nil
	}
	return &packagePublisher{service: service, repository: repository, session: work.Session, raw: raw,
		destination: filepath.Join(service.config.PersistentRoot, "playback", work.Session.ID),
		names:       make(map[string]namedPlaybackResource), checksums: make(map[string]string), iframes: newIFrameIndex(),
		published: make(map[string]string)}
}

func (p *packagePublisher) resetUnpublished() {
	if p != nil && !p.started {
		if p.broadcast != nil {
			p.broadcast.resetUnpublished()
		}
		p.names = make(map[string]namedPlaybackResource)
		p.checksums = make(map[string]string)
		p.iframes = newIFrameIndex()
		p.last = ""
		p.held = "" // a retry's identical first playlist is checked again
		p.timed = nil
		p.vodLines = nil
		if p.vod != nil && p.broadcast != nil {
			p.vod.reset()
		}
		// A new attempt has produced nothing yet; its first segment
		// sets a fresh time.
		p.progressMu.Lock()
		p.progress = producerProgress{}
		p.progressMu.Unlock()
	}
}

func (p *packagePublisher) publish(ctx context.Context, final bool) error {
	if p.service != nil {
		if err := generatedassets.CheckMediaSpace(p.service.config.PersistentRoot); err != nil {
			return err
		}
	}

	if p.broadcast != nil {
		if p.vod != nil {
			if err := p.vod.collect(); err != nil {
				return err
			}
		}
		p.noteProducerProgress()
		err := p.broadcast.publish(ctx, p, final)
		if err == nil && !final && p.started {
			// A sustained overshoot is remembered while it is delivered.
			p.service.checkRunningBitrate(ctx, p.raw, p.session)
		}
		return err
	}
	if p.vod != nil {
		return p.publishVOD(ctx, final)
	}
	if p.cached {
		return p.publishCached(ctx)
	}
	body, err := os.ReadFile(filepath.Join(p.raw, "media.m3u8"))
	if os.IsNotExist(err) && !final {
		return nil
	}
	if err != nil {
		return err
	}
	text := string(body)
	if final && !strings.Contains(text, "#EXT-X-ENDLIST") {
		return outputInvalid(errors.New("encoder did not finish the HLS playlist"))
	}
	if !final {
		text = strings.ReplaceAll(text, "#EXT-X-ENDLIST\n", "")
	} else {
		// A finished movie must not stay an event playlist. Native HLS treats
		// EVENT as live, chases the edge, and leaves the player buffering.
		text = strings.Replace(text, "#EXT-X-PLAYLIST-TYPE:EVENT", "#EXT-X-PLAYLIST-TYPE:VOD", 1)
	}
	if (text == p.last || text == p.held) && !final {
		return nil
	}
	if !strings.Contains(text, "#EXTINF:") && !final {
		return nil
	}
	if !strings.HasPrefix(text, "#EXTM3U") || len(body) > 8<<20 {
		return outputInvalid(errors.New("invalid progressive playlist"))
	}
	if !p.started && p.service != nil {
		p.service.config.Startup.detail(p.session.ID, "session_to_first_playlist_ms", nil)
	}
	// Only stat the source when we have something to publish. The local
	// playlist can be unchanged for many ticks on a cold remote filesystem.
	if err := p.sourceUnchanged(); err != nil {
		return err
	}
	if err := os.MkdirAll(p.destination, 0o750); err != nil {
		return err
	}
	snapshot, err := os.MkdirTemp(p.destination, ".snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(snapshot)
	totalDuration := 0.0
	for _, line := range strings.Split(text, "\n") {
		name := ""
		if strings.HasPrefix(line, "#EXTINF:") {
			duration, err := hlsSegmentDuration(line)
			if err != nil {
				return outputInvalid(err)
			}
			totalDuration += duration
		}
		if strings.HasPrefix(line, "#EXT-X-MAP:") {
			match := hlsMapURI.FindStringSubmatch(line)
			if len(match) != 2 {
				return outputInvalid(errors.New("invalid progressive init"))
			}
			name = match[1]
		} else if line != "" && !strings.HasPrefix(line, "#") {
			name = line
		}
		if name == "" {
			continue
		}
		if name != filepath.Base(name) || strings.ContainsAny(name, "\\?#:") || strings.HasSuffix(name, ".tmp") {
			return outputInvalid(errors.New("unsafe progressive segment"))
		}
		from := filepath.Join(p.raw, name)
		if prior, ok := p.names[name]; ok && p.started {
			from = filepath.Join(p.destination, prior.newName)
		} else if err := readableStageFile(from); err != nil {
			// The encoder listed a segment it did not write: its output.
			return outputInvalid(err)
		}
		// Writing into this viewer's own destination is the viewer's failure.
		if err := linkOrCopy(ctx, from, filepath.Join(snapshot, name)); err != nil {
			return err
		}
	}
	if totalDuration <= 0 {
		return outputInvalid(errors.New("progressive playlist has no complete segments"))
	}
	// Probe a finite snapshot, never the live playlist that FFprobe could follow.
	if !p.started && !final && !p.joining {
		if held, err := p.checkFirstSnapshot(ctx, snapshot, text, totalDuration); err != nil || held {
			return err
		}
	}
	if err := os.WriteFile(filepath.Join(snapshot, "media.m3u8"), []byte(text), 0o640); err != nil {
		return err
	}
	if info, err := os.Stat(filepath.Join(p.raw, "captions.vtt")); err == nil && info.Mode().IsRegular() {
		if err := linkOrCopy(ctx, filepath.Join(p.raw, "captions.vtt"), filepath.Join(snapshot, "captions.vtt")); err != nil {
			return err
		}
	}
	// Read once per viewer, so every snapshot lists the same document.
	if !p.chaptersRead {
		p.chapters, p.chaptersRead = p.service.sessionChapters(ctx, p.session), true
	}
	stageChapters(snapshot, p.chapters)
	resources, err := rewritePlaybackSnapshot(ctx, p.session.ID, snapshot, expectedBandwidth(p.session), p.names, p.checksums, p.iframes,
		playbackStreamPlan(p.session).ExpectedDurationMS,
		p.session.StartPositionMS)
	if err != nil {
		return err
	}
	if err := p.install(ctx, snapshot, resources, final); err != nil {
		return err
	}
	p.last = text
	return nil
}

// install publishes a rewritten snapshot's resources: timed actions, files
// in the viewer's destination, then the catalog.
func (p *packagePublisher) install(ctx context.Context, snapshot string, resources []storage.CreatePlaybackResourceParams,
	final bool) error {
	beforeInstall := time.Now()
	var err error
	if p.timed == nil {
		p.timed, err = p.service.materializeTimedActionResources(ctx, snapshot, p.session)
		if err != nil {
			return err
		}
	} else {
		for _, resource := range p.timed {
			name := filepath.Base(resource.StorageKey)
			if err := linkOrCopy(ctx, filepath.Join(p.destination, name), filepath.Join(snapshot, name)); err != nil {
				return err
			}
		}
	}
	resources = append(resources, p.timed...)
	for i := range resources {
		resource := &resources[i]
		name := filepath.Base(resource.StorageKey)
		if strings.HasSuffix(name, ".m3u8") {
			name = resource.ID + "-" + resource.ChecksumSHA256 + ".m3u8"
		}
		target := filepath.Join(p.destination, name)
		if _, err := os.Stat(target); os.IsNotExist(err) {
			// A temporary sibling ensures cross-filesystem copies are never observable.
			temp := target + ".tmp"
			if err := linkOrCopy(ctx, filepath.Join(snapshot, filepath.Base(resource.StorageKey)), temp); err != nil {
				return err
			}
			if err := os.Rename(temp, target); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		resource.StorageKey = filepath.ToSlash(filepath.Join("playback", p.session.ID, name))
	}
	if final {
		_, err = p.service.repository.CompletePlaybackSession(ctx, p.session.ID, resources)
	} else {
		changed := make([]storage.CreatePlaybackResourceParams, 0, 4)
		for _, resource := range resources {
			if p.published[resource.ID] != resource.ChecksumSHA256 {
				changed = append(changed, resource)
			}
		}
		if len(changed) > 0 {
			_, err = p.repository.PublishPlaybackResources(ctx, p.session.ID, changed)
		}
	}
	if err != nil {
		return err
	}
	if !p.started {
		p.service.config.Startup.detail(p.session.ID, "install_ms", time.Since(beforeInstall).Milliseconds())
		p.service.config.Startup.detail(p.session.ID, "opening_held", p.held != "")
	}
	p.started = true
	markStagePublished(p.raw) // a later overshoot keeps serving this package
	p.service.config.Startup.FirstSegmentPublished(p.session.ID)
	p.service.notifyMaster(p.session.ID)
	for _, resource := range resources {
		p.published[resource.ID] = resource.ChecksumSHA256
	}
	// Keep recent immutable manifest revisions for in-flight HTTP readers.
	files, _ := os.ReadDir(p.destination)
	for _, file := range files {
		if !strings.HasSuffix(file.Name(), ".m3u8") {
			continue
		}
		info, err := file.Info()
		if err != nil || time.Since(info.ModTime()) < 5*time.Minute {
			continue
		}
		current := false
		for _, resource := range resources {
			if filepath.Base(resource.StorageKey) == file.Name() {
				current = true
				break
			}
		}
		if !current {
			_ = os.Remove(filepath.Join(p.destination, file.Name()))
		}
	}
	return nil
}

// boundedCommandOutput keeps FFmpeg's first KiB of output. Its methods are
// safe for concurrent use, so stdout and stderr may be separate pipes.
type boundedCommandOutput struct {
	mu    sync.Mutex
	bytes []byte
}

func (b *boundedCommandOutput) Write(data []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	count := min(len(data), 1024-len(b.bytes))
	b.bytes = append(b.bytes, data[:count]...)
	return len(data), nil
}

// String is the output kept.
func (b *boundedCommandOutput) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return string(b.bytes)
}

// outputInvalid marks an error that describes the encode's own output.
func outputInvalid(err error) error { return &outputValidationError{err: err} }

// readableStageFile checks a file the encoder's playlist names in its stage:
// present, a regular file, and readable.
func readableStageFile(path string) error {
	file, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("encoder output segment: %w", err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return fmt.Errorf("encoder output segment: %w", err)
	}
	if !info.Mode().IsRegular() {
		return fmt.Errorf("encoder output segment %s is not a file", filepath.Base(path))
	}
	return nil
}
