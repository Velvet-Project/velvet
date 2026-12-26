package playback

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// A cached package is complete, so its viewer gets the final playlists at once
// with the opening segments. The other segments follow in batches. A request
// for one that is not published yet waits (AwaitSegment), cuts the current
// batch short and is served next, with the segments after it. Batches are
// bounded by time: without hard links every segment is a copy.
const (
	cachedOpeningSegments = 30
	cachedSegmentBatch    = 1000
	// cachedPublicationGrace keeps a finished publication known, for a request
	// that looked its segment up just before the last batch.
	cachedPublicationGrace = time.Minute
)

// cachedBatchTime bounds a batch, and cachedWaiterTime one that a viewer
// waits for. Tests change them.
var (
	cachedBatchTime  = 500 * time.Millisecond
	cachedWaiterTime = 100 * time.Millisecond
)

// testHookCachedFile runs before a cached file is linked, and
// testHookCachedOpening before a publication is registered (tests only).
var testHookCachedFile, testHookCachedOpening func()

// cachedPublication is one session's segments, in playlist order.
type cachedPublication struct {
	mu        sync.Mutex
	segments  []namedPlaybackResource
	indexes   map[string]int // by resource ID
	taken     []bool         // published, or in the current batch
	published []bool
	left      int // not taken yet
	cursor    int // where the next batch goes on
	want      int // the segment a viewer waits for, or -1
	ended     bool
	changed   chan struct{} // closed and replaced when a batch is published
}

// newCachedPublication starts after the opening, whose segments it marks published.
func newCachedPublication(segments []namedPlaybackResource, opening []int) *cachedPublication {
	publication := &cachedPublication{segments: segments, indexes: make(map[string]int, len(segments)),
		taken: make([]bool, len(segments)), published: make([]bool, len(segments)),
		left: len(segments) - len(opening), want: -1, changed: make(chan struct{})}
	for index, resource := range segments {
		publication.indexes[resource.id] = index
	}
	for _, index := range opening {
		publication.taken[index], publication.published[index] = true, true
		publication.cursor = index + 1
	}
	return publication
}

// take is the next segment to publish: the one a viewer waits for (awaited),
// else the next one after the last taken. more is false after the last one.
func (publication *cachedPublication) take() (index int, awaited, more bool) {
	publication.mu.Lock()
	defer publication.mu.Unlock()
	if want := publication.want; want >= 0 && !publication.taken[want] {
		publication.cursor, awaited = want, true
	}
	publication.want = -1
	for index = publication.cursor % len(publication.taken); publication.taken[index]; {
		index = (index + 1) % len(publication.taken)
	}
	publication.taken[index] = true
	publication.cursor = index + 1
	publication.left--
	return index, awaited, publication.left > 0
}

func (publication *cachedPublication) awaited() bool {
	publication.mu.Lock()
	defer publication.mu.Unlock()
	return publication.want >= 0
}

func (publication *cachedPublication) publish(indexes []int) {
	publication.mu.Lock()
	defer publication.mu.Unlock()
	for _, index := range indexes {
		publication.published[index] = true
	}
	publication.wake()
}

func (publication *cachedPublication) end() {
	publication.mu.Lock()
	defer publication.mu.Unlock()
	publication.ended = true
	publication.wake()
}

func (publication *cachedPublication) wake() {
	close(publication.changed)
	publication.changed = make(chan struct{})
}

// await returns nil once resourceID can be looked up again: it is published,
// or the publication ended and the session says how.
func (publication *cachedPublication) await(ctx context.Context, resourceID string) error {
	timer := time.NewTimer(vodSegmentWait)
	defer timer.Stop()
	for {
		publication.mu.Lock()
		index, known := publication.indexes[resourceID]
		ready, changed := publication.ended || known && publication.published[index], publication.changed
		if known && !ready {
			publication.want = index
		}
		publication.mu.Unlock()
		if !known {
			return ErrSegmentUnknown
		}
		if ready {
			return nil
		}
		select {
		case <-changed:
		case <-timer.C:
			return ErrSegmentPending
		case <-ctx.Done():
			return ctx.Err()
		}
	}
}

// endCachedPublication wakes the waiters of sessionID's publication. It runs
// once the session's outcome is stored, so a woken request reads that outcome.
func (service *DeliveryService) endCachedPublication(sessionID string) {
	if value, ok := service.cachedSessions.Load(sessionID); ok {
		value.(*cachedPublication).end()
		time.AfterFunc(cachedPublicationGrace, func() { service.cachedSessions.CompareAndDelete(sessionID, value) })
	}
}

// publishCached publishes the complete cached package in raw. The producer
// holds the package's lock, so the cache cannot evict it meanwhile.
func (p *packagePublisher) publishCached(ctx context.Context) error {
	err := p.publishCachedPackage(ctx)
	if err != nil && p.started && ctx.Err() == nil {
		// Playback began: the client continues in a new session.
		return fmt.Errorf("%w: %w", ErrRestartRequired, err)
	}
	return err
}

func (p *packagePublisher) publishCachedPackage(ctx context.Context) error {
	files := readPackageIndex(p.raw)
	for name, file := range files {
		if file.Keyframe != nil {
			p.iframes.segments[name] = iframeSpan{offset: file.Keyframe[0], length: file.Keyframe[1]}
		}
	}
	listed, err := namePlaybackPlaylist(p.session.ID, filepath.Join(p.raw, "media.m3u8"), p.session.StartPositionMS, p.named)
	if err != nil {
		return err
	}
	for index, line := range listed.lines {
		// A finished movie is no event playlist (see publish).
		if line == "#EXT-X-PLAYLIST-TYPE:EVENT" {
			listed.lines[index] = "#EXT-X-PLAYLIST-TYPE:VOD"
		}
	}
	measured, _ := measureHLSSegments(p.raw)
	iframe, iframeErr := buildIFramePlaylist(p.raw, listed.lines, listed.inits, listed.segments, p.iframes)
	attrs := streamAttributes(p.raw, listed.inits, p.iframes)

	if err := os.MkdirAll(p.destination, 0o750); err != nil {
		return err
	}
	if err := p.cachedPackageFits(files); err != nil {
		return err
	}
	snapshot, err := os.MkdirTemp(p.destination, ".snapshot-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(snapshot)
	opening, placed := map[string]namedPlaybackResource{}, map[string]bool{}
	link := func(name string) error {
		opening[name] = listed.resources[name]
		return linkCachedFile(ctx, filepath.Join(p.raw, name), filepath.Join(snapshot, name))
	}
	var segments []namedPlaybackResource
	resume, seconds, covered := sessionResumeMS(p.session.ID), 0.0, 0
	for index, line := range listed.lines {
		if strings.HasPrefix(line, "#EXTINF:") {
			duration, err := hlsSegmentDuration(line)
			if err != nil {
				return err
			}
			seconds += duration
		}
		name, segment := listed.segments[index]
		if !segment {
			if name = listed.inits[index]; name == "" {
				continue
			}
		}
		if files[name].SHA256 == "" {
			return fmt.Errorf("cached package does not hold %q", name)
		}
		if placed[name] {
			continue
		}
		placed[name] = true
		if segment {
			segments = append(segments, listed.resources[name])
			if seconds*1000 <= float64(resume) {
				covered = len(segments)
			}
		} else if err := link(name); err != nil {
			return err
		}
	}
	first, began := cachedOpening(len(segments), covered), time.Now()
	for number, index := range first {
		// The segments a player asks for at once, then more while they are cheap.
		if number >= 6 && time.Since(began) > cachedBatchTime {
			first = first[:number]
			break
		}
		if err := link(segments[index].oldName); err != nil {
			return err
		}
	}
	if _, captioned := files["captions.vtt"]; captioned {
		if err := linkOrCopy(ctx, filepath.Join(p.raw, "captions.vtt"), filepath.Join(snapshot, "captions.vtt")); err != nil {
			return err
		}
	}
	if !p.chaptersRead {
		p.chapters, p.chaptersRead = p.service.sessionChapters(ctx, p.session), true
	}
	stageChapters(snapshot, p.chapters)
	resources, err := finishPlaybackSnapshot(ctx, p.session.ID, snapshot,
		masterBandwidth(expectedBandwidth(p.session), measured, true), p.named, listed.lines, opening, iframe, iframeErr,
		attrs, p.checksums, listed.seconds, playbackStreamPlan(p.session).ExpectedDurationMS)
	if err != nil {
		return err
	}
	if len(first) == len(segments) {
		return p.install(ctx, snapshot, resources, true)
	}
	publication := newCachedPublication(segments, first)
	if testHookCachedOpening != nil {
		testHookCachedOpening()
	}
	// Known before the playlist is, so no listed segment is ever missing.
	p.service.cachedSessions.Store(p.session.ID, publication)
	if ctx.Err() != nil {
		// The viewer's delivery may have ended before the publication was known.
		p.service.endCachedPublication(p.session.ID)
		return ctx.Err()
	}
	if err := p.install(ctx, snapshot, resources, false); err != nil {
		return err
	}
	for more := true; more; {
		if more, err = p.publishCachedBatch(ctx, files, publication); err != nil {
			return err
		}
	}
	return nil
}

// cachedOpening lists the segments to publish first: the title's first ones
// and, for a viewer who resumes, those around the start at index resume.
func cachedOpening(count, resume int) []int {
	resume = min(resume, count-1)
	var opening []int
	add := func(from, to int) {
		for index := max(from, 0); index < min(to, count) && len(opening) < cachedOpeningSegments; index++ {
			if !slices.Contains(opening, index) {
				opening = append(opening, index)
			}
		}
	}
	if resume > 0 {
		add(0, 3)
		add(resume-1, count)
	}
	add(0, count)
	return opening
}

func linkCachedFile(ctx context.Context, from, to string) error {
	if testHookCachedFile != nil {
		testHookCachedFile()
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	return linkOrCopy(ctx, from, to)
}

// cachedPackageFits fails when the package must be copied and does not fit,
// before playback begins on a disk that then runs full.
func (p *packagePublisher) cachedPackageFits(files map[string]cachedPackageFile) error {
	probe := filepath.Join(p.destination, ".link")
	if linkFile(filepath.Join(p.raw, "media.m3u8"), probe) == nil {
		return os.Remove(probe)
	}
	var size int64
	for _, file := range files {
		size += file.Size
	}
	return generatedassets.CheckMediaFits(p.destination, uint64(size))
}

// publishCachedBatch links segments into the viewer's destination, then
// catalogs them. A file is unreachable until its row is committed.
func (p *packagePublisher) publishCachedBatch(ctx context.Context, files map[string]cachedPackageFile,
	publication *cachedPublication) (more bool, err error) {
	var indexes []int
	var resources []storage.CreatePlaybackResourceParams
	began, limit := time.Now(), cachedBatchTime
	for more = true; more && len(indexes) < cachedSegmentBatch; {
		var index int
		var awaited bool
		index, awaited, more = publication.take()
		if awaited {
			limit = cachedWaiterTime
		}
		resource := publication.segments[index]
		if err := linkCachedFile(ctx, filepath.Join(p.raw, resource.oldName), filepath.Join(p.destination, resource.newName)); err != nil {
			return false, err
		}
		file := files[resource.oldName]
		indexes = append(indexes, index)
		resources = append(resources, storage.CreatePlaybackResourceParams{ID: resource.id, Kind: resource.kind,
			SequenceNumber: resource.sequence, StorageKey: filepath.ToSlash(filepath.Join("playback", p.session.ID, resource.newName)),
			ContentType: resource.contentType, SizeBytes: file.Size, ChecksumSHA256: file.SHA256})
		if time.Since(began) >= limit || publication.awaited() {
			break
		}
	}
	if more {
		_, err = p.repository.PublishPlaybackResources(ctx, p.session.ID, resources)
	} else {
		_, err = p.service.repository.CompletePlaybackSession(ctx, p.session.ID, resources)
	}
	if err == nil {
		publication.publish(indexes)
	}
	return more, err
}
