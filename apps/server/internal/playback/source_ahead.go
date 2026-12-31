package playback

import (
	"context"
	"log/slog"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type sourceRange struct{ start, length int64 }

// A copied stream needs approximately two seconds of source bytes before
// its first playlist. Bound even a malformed bitrate and never advise a
// zero length (which would mean the entire file).
func copyPrefixBytes(size, bitrate int64) int64 {
	return min(max(0, size), max(2<<20, min(32<<20, bitrate/4)))
}

// A cold index can take as long to read as FFmpeg's probe. Submit the
// opening packets with the index, before we know the exact keyframe offsets.
// A distant seek only needs the probe here. Its media is advised separately.
func coldPrefix(size, bitrate, positionMS int64) int64 {
	if positionMS > 0 {
		return max(0, min(size, 1<<20))
	}
	return min(12<<20, copyPrefixBytes(size, bitrate))
}

// Submit bounded requests even for the larger indexed windows. Never let
// a zero length reach fadvise, where it would mean the rest of the file.
func adviseChunks(ctx context.Context, start, length int64, advise func(int64, int64) error) bool {
	if start < 0 || length <= 0 {
		return false
	}
	for length > 0 {
		n := min(length, 2<<20)
		if ctx.Err() != nil || advise(start, n) != nil {
			return false
		}
		start, length = start+n, length-n
	}
	return true
}

// Start the first packets and a possible trailing MP4 index before
// blocking on a box header. Large single WILLNEED calls may be capped
// by the filesystem. Keep each request small and the total bounded by
// the caller's prefix plus at most one MiB for the index.
func adviseOpening(ctx context.Context, path string, size, prefix int64, advise func(int64, int64) error) (int64, bool) {
	const chunk = 2 << 20
	prefix = min(prefix, size, 32<<20)
	if prefix <= 0 || ctx.Err() != nil || advise(0, min(chunk, prefix)) != nil {
		return 0, false
	}
	var tail int64
	switch strings.ToLower(filepath.Ext(path)) {
	case ".mp4", ".m4v", ".mov":
		tail = min(size-prefix, 1<<20)
		if tail > 0 && ctx.Err() == nil && advise(size-tail, tail) != nil {
			tail = 0
		}
	}
	if prefix > chunk && !adviseChunks(ctx, chunk, prefix-chunk, advise) {
		return tail, false
	}
	return tail, ctx.Err() == nil
}

// A large moov can extend beyond either initial hint. On the random-access
// descriptor start those missing pages before the single contiguous ReadAt.
// Only advise a bounded box wholly inside the validated source.
func adviseColdIndex(ctx context.Context, size, prefix, tail, off, length int64, advise func(int64, int64) error) {
	if off < 0 || off > size || length <= 0 || length > resumeMoovMax+16 || length > size-off {
		return
	}
	start := max(off, min(prefix, 32<<20))
	end := min(off+length, size-tail)
	if end > start {
		adviseChunks(ctx, start, end-start, advise)
	}
}

// Copies with audio pass-through have no VOD grid. At the beginning of
// the file, issue advice without waiting for the MP4 index. A resume
// instead needs the real keyframe location, as for a transcode.
func (service *DeliveryService) hintCopyStart(ctx context.Context, input string, info os.FileInfo, work storage.PlaybackSessionWork) {
	if runtime.GOOS != "linux" || ctx.Err() != nil || info.Size() <= 0 {
		return
	}
	s := work.Session
	start := time.Now()
	go sourceroot.HintCephPlayback(ctx, input, info, false, func(f *os.File) {
		if s.StartPositionMS > 0 {
			prefix := coldPrefix(info.Size(), s.Bitrate, s.StartPositionMS)
			service.hintPlaybackStart(ctx, f, info, func() int64 { return s.StartPositionMS }, segmentMS, prefix, s.ID, work.SourceSHA256, start, false)
			return
		}
		opened := time.Now()
		length := copyPrefixBytes(info.Size(), s.Bitrate)
		tail, ok := adviseOpening(ctx, input, info.Size(), length, func(start, count int64) error {
			return sourceroot.AdvisePlaybackRange(f, start, count)
		})
		advised := time.Now()
		if ctx.Err() != nil {
			return
		}
		// Advice may return before any pages arrive. Sample the header
		// FFmpeg also needs on this bounded worker, never on the producer.
		var b [1]byte
		_, readErr := f.ReadAt(b[:], 0)
		readMS := time.Since(advised).Milliseconds()
		slog.Info("playback Ceph copy opening", "session_id", s.ID, "bytes", length,
			"open_ms", opened.Sub(start).Milliseconds(), "advise_ms", advised.Sub(opened).Milliseconds(),
			"advised", ok, "tail_bytes", tail, "header_read_ms", readMS, "header_read", readErr == nil)
	})
}

// Add only the bytes outside the opening window. Header and first
// packets are usually adjacent, but the index may instead be at EOF.
func (e *resumeIndex) probeRanges(start, length int64, warmHeader bool) []sourceRange {
	size := e.info.Size()
	var ranges []sourceRange
	add := func(from, to int64) {
		if from < 0 || to > size || to <= from {
			return
		}
		if n := len(ranges); n > 0 && ranges[n-1].start+ranges[n-1].length >= from {
			last := &ranges[n-1]
			end := max(last.start+last.length, to)
			last.start = min(last.start, from)
			last.length = end - last.start
			return
		}
		ranges = append(ranges, sourceRange{from, to - from})
	}
	if warmHeader {
		add(0, min(size, 64<<10))
	}
	first := e.offsets[0]
	if warmHeader && e.moovStart <= first {
		add(e.moovStart, e.moovStart+e.moovLen)
	}
	if first > 0 && first < size {
		add(max(0, first-(64<<10)), first+min(size-first, 1<<20))
	}
	if warmHeader && e.moovStart > first {
		add(e.moovStart, e.moovStart+e.moovLen)
	}
	var out []sourceRange
	for _, r := range ranges {
		end := r.start + r.length
		if r.start < start {
			out = append(out, sourceRange{r.start, min(end, start) - r.start})
		}
		if end > start+length {
			from := max(r.start, start+length)
			out = append(out, sourceRange{from, end - from})
		}
	}
	return out
}

// Follow encoder progress, never the player's speculative requests. No
// source work runs on the producer, and slow advice coalesces to the latest
// position. A new FFmpeg run (including seeks) gets a new window.
func (service *DeliveryService) followSource(ctx context.Context, watch ffmpegWatch) {
	vod, p := watch.vod, watch.publisher
	if runtime.GOOS != "linux" || vod.parts != nil || p.sourceInfo == nil || vod.sourceDigest == "" {
		return
	}
	path, info := p.input, p.sourceInfo
	go func() {
		// Start the runway during FFmpeg setup on an index hit. On a
		// miss, give the startup read until the first segment, without
		// starting a second index read or opening an unindexed source.
		cache := &service.resumeIndexes
		lookup := func() *resumeIndex {
			cache.mu.Lock()
			defer cache.mu.Unlock()
			return cache.lookupLocked(info, vod.sourceDigest)
		}
		// Only this background reader waits. Give the opening worker a short
		// head start to register a cold index and submit the first window.
		if watch.base == vod.first && vod.openingHint != nil {
			select {
			case <-ctx.Done():
				return
			case <-vod.openingHint:
			case <-time.After(100 * time.Millisecond):
			}
		}
		index := lookup()
		if index == nil {
			if _, ok := vod.nextReadPosition(ctx, watch.outputRoot, watch.base); !ok {
				return
			}
			if index = lookup(); index == nil {
				return
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-index.ready:
		}
		if index.aborted || !index.valid() {
			return
		}
		last := watch.base - 1
		var through int64
		// Skip overlapping pages when the startup worker already
		// submitted the range containing this run's first keyframe.
		first := index.offset(vod.starts[watch.base])
		if first == 0 {
			first = index.offsets[0]
		}
		index.advisedMu.Lock()
		if time.Since(index.advisedAt) < 30*time.Second && first >= index.advisedStart && first < index.advisedEnd {
			through = index.advisedEnd
		}
		index.advisedMu.Unlock()
		if index.aheadRange(vod.starts[watch.base], through).length == 0 {
			last = watch.base
			if _, ok := vod.nextReadPosition(ctx, watch.outputRoot, last); !ok {
				return
			}
		}
		sourceroot.FollowCephPlayback(ctx, path, info, func(f *os.File) {
			for {
				next, ok := vod.nextReadPosition(ctx, watch.outputRoot, last)
				if !ok {
					return
				}
				last = next
				r := index.streamRange(vod.starts[next], through, next > watch.base && watch.highBitrateTranscode())
				if r.length == 0 {
					continue
				}
				if ctx.Err() != nil {
					return
				}
				began := time.Now()
				advised := adviseChunks(ctx, r.start, r.length, func(start, length int64) error {
					return sourceroot.AdvisePlaybackRange(f, start, length)
				})
				if d := time.Since(began); d >= time.Second || next == watch.base {
					slog.Info("playback Ceph stream read ahead", "session_id", watch.session.ID, "segment", next, "bytes", r.length, "advise_ms", d.Milliseconds(), "advised", advised)
				}
				if !advised {
					return
				}
				through = r.start + r.length
			}
		})
	}()
}

func (vod *vodRunner) nextReadPosition(ctx context.Context, dir string, last int) (int, bool) {
	for ctx.Err() == nil {
		vod.mu.Lock()
		next, changed := vod.run.next, vod.changed
		stop := vod.closed || vod.run.dir != dir || vod.want != -1 || next >= vod.end
		vod.mu.Unlock()
		if stop {
			return 0, false
		}
		if next > last {
			return next, true
		}
		select {
		case <-ctx.Done():
			return 0, false
		case <-changed:
		}
	}
	return 0, false
}

const (
	sourceWindowBytes  = 32 << 20
	maxSeekWindowBytes = 2 * sourceWindowBytes
)

// FFmpeg must decode from the preceding keyframe before it can emit the
// requested frame. A long GOP can consume the entire normal window before
// the first output segment wakes the follower. Use only known adjacent
// offsets to budget extra room. Never treat the rest of the file as a GOP.
func (e *resumeIndex) preroll(ms int64, next int) (age, span int64) {
	if next == 0 || next >= len(e.times) {
		return 0, 0
	}
	return ms - e.times[next-1], e.offsets[next] - e.offsets[next-1]
}

// Validated keyframes bound advice by both media time and bytes. Avoid
// small repeated syscalls and never pass length zero (through EOF).
func (e *resumeIndex) aheadRange(ms, through int64) sourceRange {
	return e.streamRange(ms, through, false)
}

func (e *resumeIndex) streamRange(ms, through int64, highBitrate bool) sourceRange {
	i := sort.Search(len(e.times), func(i int) bool { return e.times[i] > ms })
	left := e.offsets[max(0, i-1)]
	j := sort.Search(len(e.times), func(i int) bool { return e.times[i] >= ms && e.times[i]-ms >= 8000 })
	right := e.info.Size()
	if j < len(e.offsets) {
		right = e.offsets[j]
	}
	window := int64(sourceWindowBytes)
	if age, span := e.preroll(ms, i); age >= segmentMS && span > sourceWindowBytes/2 {
		window += min(span, maxSeekWindowBytes-sourceWindowBytes)
	}
	// After the opening, keep up with faster-than-realtime transcodes.
	// Expand only to an indexed boundary, never to an unknown tail.
	if highBitrate && j < len(e.offsets) {
		window = maxSeekWindowBytes
	}
	end := left + min(right-left, window)
	from := max(left, through)
	if end <= from || (through > 0 && end-from < 2<<20 && end < e.info.Size()) {
		return sourceRange{}
	}
	return sourceRange{from, end - from}
}
