package playback

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"slices"
	"sort"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
)

// Retain only compact keyframe pairs, never the moov bytes. At most
// 16 * keyframeIndexMax pairs (25.6 MB) stay in the cache.
const resumeIndexLimit = 16

// Long, high-frame-rate sources can have more than 8 MiB of sample
// tables. Bound the transient moov payload per hint worker separately
// from the compact keyframe cache and its disk budget.
const resumeMoovMax = 16 << 20

type resumeIndexCache struct {
	root    string
	diskMu  sync.Mutex
	mu      sync.Mutex
	entries []*resumeIndex // most recently used first
}

type resumeIndex struct {
	digest                   string
	moovStart, moovLen       int64
	advisedMu                sync.Mutex
	advisedAt                time.Time
	advisedStart, advisedEnd int64
	info                     os.FileInfo
	ready                    chan struct{}
	aborted                  bool
	times, offsets           []int64
}

func (c *resumeIndexCache) lookupLocked(info os.FileInfo, digest string) *resumeIndex {
	for i, e := range c.entries {
		if digest == e.digest && info.Size() == e.info.Size() && info.ModTime().Equal(e.info.ModTime()) && os.SameFile(info, e.info) {
			copy(c.entries[1:i+1], c.entries[:i])
			c.entries[0] = e
			return e
		}
	}
	return nil
}

// findMoov treats unsupported files and I/O failures alike. Only cache
// negative results when every requested read succeeded.
type resumeReader struct {
	ctx    context.Context
	file   io.ReaderAt
	failed bool
}

func (r *resumeReader) ReadAt(p []byte, off int64) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := readIndexRange(r.ctx, r.file, p, off)
	if err != nil {
		r.failed = true
	}
	return n, err
}

// One contiguous read performed better on cold Ceph sources than splitting
// a single index across two or four concurrent reads on the same inode.
func readIndexRange(ctx context.Context, file io.ReaderAt, p []byte, off int64) (int, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	return file.ReadAt(p, off)
}

// Coalesce detail and active reads. No filesystem work under the lock.
func (c *resumeIndexCache) load(ctx context.Context, file io.ReaderAt, info os.FileInfo, digest string, prefix int64) (*resumeIndex, string, time.Duration) {
	retry := true
	var wait time.Duration
lookup:
	c.mu.Lock()
	if e := c.lookupLocked(info, digest); e != nil {
		c.mu.Unlock()
		kind := "hit"
		select {
		case <-e.ready:
		default:
			kind = "joined"
			before := time.Now()
			select {
			case <-ctx.Done():
				return nil, "cancelled", time.Since(before)
			case <-e.ready:
				wait = time.Since(before)
			}
		}

		// A replacement seek can outlive the request that started the read.
		if e.aborted && retry && ctx.Err() == nil {
			retry = false
			goto lookup
		}
		if e.aborted {
			return nil, "aborted", wait
		}
		if e.times == nil {
			kind = "negative"
		}
		return e, kind, wait
	}
	e := &resumeIndex{info: info, digest: digest, ready: make(chan struct{})}
	if len(c.entries) == resumeIndexLimit {
		c.entries = c.entries[:resumeIndexLimit-1]
	}
	c.entries = slices.Insert(c.entries, 0, e)
	c.mu.Unlock()
	if ctx.Err() == nil && c.restore(e) {
		close(e.ready)
		return e, "disk", wait
	}
	// On a miss even the first box header can require a cold remote
	// read. Start the probe prefix before walking boxes on the random FD.
	var tail int64
	var primed bool
	var primedAt time.Time
	f, _ := file.(*os.File)
	advise := func(start, count int64) error {
		return sourceroot.AdvisePlaybackRange(f, start, count)
	}
	if f != nil && ctx.Err() == nil && info.Size() > 0 {
		tail, primed = adviseOpening(ctx, f.Name(), info.Size(), prefix, advise)
		primedAt = time.Now()
	}
	reader := resumeReader{ctx: ctx, file: file}
	moov, _ := findMoovAt(&reader, resumeMoovMax, 16, func(off, size int64) {
		e.moovStart, e.moovLen = off, size
		if primed {
			adviseColdIndex(ctx, info.Size(), prefix, tail, off, size, advise)
		}
	})
	if moov != nil && ctx.Err() == nil {
		times, track := mp4KeyframesFromMoov(ctx, moov)
		if track != nil && slices.IsSorted(times) {
			if offsets := mp4SampleOffsets(ctx, track.stbl, track.sync); offsets != nil {
				e.times, e.offsets = times, offsets
			}
		}
	}
	if f, ok := file.(*os.File); ok && e.times != nil {
		current, err := f.Stat()
		if err != nil || current.Size() != info.Size() || !current.ModTime().Equal(info.ModTime()) {
			reader.failed = true
		}
	}
	// An unsupported index still received the bitrate-sized prefix above.
	// Publish its actual coverage before waking any joined readers.
	if primed && len(e.offsets) == 0 {
		e.advisedAt, e.advisedEnd = primedAt, min(prefix, info.Size(), 32<<20)
	}
	if reader.failed || ctx.Err() != nil {
		e.aborted = true
		c.mu.Lock()
		c.entries = slices.DeleteFunc(c.entries, func(entry *resumeIndex) bool { return entry == e })
		c.mu.Unlock()
	}
	close(e.ready)
	if e.aborted {
		return nil, "aborted", wait
	}
	if e.times == nil {
		return e, "unsupported", wait
	}
	return e, "read", wait
}

// This only guides read-ahead. FFmpeg still seeks on its own.
func (e *resumeIndex) offset(startMS int64) int64 {
	if e == nil || startMS <= 0 {
		return 0
	}
	i := sort.Search(len(e.times), func(i int) bool { return e.times[i] > startMS })
	if i == 0 {
		return 0
	}
	return e.offsets[i-1]
}

// Walk chunk runs and increasing sync samples together. Variable-sized
// samples within the same chunk are summed only once.
func mp4SampleOffsets(ctx context.Context, stbl []byte, samples []uint32) []int64 {
	runs, _ := mp4Child(stbl, "stsc")
	if len(runs) < 20 || uint64(binary.BigEndian.Uint32(runs[4:]))*12 != uint64(len(runs)-8) || binary.BigEndian.Uint32(runs[8:]) != 1 {
		return nil
	}
	offsets, ok := mp4Child(stbl, "stco")
	width := 4
	if !ok {
		offsets, _ = mp4Child(stbl, "co64")
		width = 8
	}
	if len(offsets) < 8 || uint64(binary.BigEndian.Uint32(offsets[4:]))*uint64(width) != uint64(len(offsets)-8) {
		return nil
	}
	sizes, _ := mp4Child(stbl, "stsz")
	if len(sizes) < 12 || len(samples) == 0 || binary.BigEndian.Uint32(sizes[8:]) < samples[len(samples)-1] {
		return nil
	}
	fixed := uint64(binary.BigEndian.Uint32(sizes[4:]))
	if fixed == 0 && uint64(len(sizes)-12) < 4*uint64(samples[len(samples)-1]) {
		return nil
	}
	chunks := uint64((len(offsets) - 8) / width)
	result := make([]int64, 0, len(samples))
	runStart := uint64(1)
	for run := runs[8:]; len(run) > 0; run = run[12:] {
		if ctx.Err() != nil {
			return nil
		}
		first := uint64(binary.BigEndian.Uint32(run))
		per := uint64(binary.BigEndian.Uint32(run[4:]))
		next := chunks + 1
		if len(run) > 12 {
			next = uint64(binary.BigEndian.Uint32(run[12:]))
		}
		if first == 0 || next <= first || next > chunks+1 || per == 0 {
			return nil
		}
		runEnd := runStart + (next-first)*per
		var priorChunk, cursor, base uint64
		for len(samples) > 0 && uint64(samples[0]) < runEnd {
			sample := uint64(samples[0])
			samples = samples[1:]
			if sample < runStart || sample < cursor {
				return nil
			}
			chunk := first + (sample-runStart)/per
			if chunk != priorChunk {
				priorChunk = chunk
				cursor = runStart + (chunk-first)*per
				entry := offsets[8+(chunk-1)*uint64(width):]
				if width == 4 {
					base = uint64(binary.BigEndian.Uint32(entry))
				} else {
					base = binary.BigEndian.Uint64(entry)
				}
			}
			extra := (sample - cursor) * fixed
			if fixed == 0 {
				for ; cursor < sample; cursor++ {
					if cursor%4096 == 0 && ctx.Err() != nil {
						return nil
					}
					extra += uint64(binary.BigEndian.Uint32(sizes[12+4*(cursor-1):]))
				}
			}
			if base == 0 || base+extra < base || int64(base+extra) < 0 {
				return nil
			}
			base += extra
			cursor = sample
			result = append(result, int64(base))
		}
		runStart = runEnd
		if len(samples) == 0 {
			return result
		}
	}
	return nil
}

// All advice uses a private descriptor. A durable hit can warm the MP4
// header and the *actual* opening media together, even for a tail moov.
func (service *DeliveryService) hintPlaybackStart(ctx context.Context, file *os.File, info os.FileInfo,
	position func() int64, stepMS, prefix int64, sessionID, digest string, hinted time.Time, follow bool) bool {
	beforeIndex := time.Now()
	index, kind, wait := service.resumeIndexes.load(ctx, file, info, digest, prefix)
	beforeAdvice := time.Now()
	if ctx.Err() != nil || index == nil {
		return false
	}
	startMS := position()
	offset := index.offset(startMS)
	if offset == 0 && len(index.offsets) > 0 {
		offset = index.offsets[0]
	}
	start, length := index.startupRange(startMS, offset, stepMS, prefix, follow)
	if length == 0 {
		return false
	}
	advised, duplicate := index.advise(ctx, file, start, length, kind == "disk" || kind == "hit")
	if follow && sessionID != "" && startMS > 0 && len(index.times) > 0 {
		next := sort.Search(len(index.times), func(i int) bool { return index.times[i] > startMS })
		if age, span := index.preroll(startMS, next); span > 0 {
			service.config.Startup.detail(sessionID, "seek_preroll_ms", age)
			service.config.Startup.detail(sessionID, "seek_gop_bytes", span)
		}
	}
	slog.Info("playback Ceph read ahead", "session_id", sessionID, "open_ms", beforeIndex.Sub(hinted).Milliseconds(),
		"resume_index", kind, "join_wait_ms", wait.Milliseconds(), "resume_index_ms", beforeAdvice.Sub(beforeIndex).Milliseconds(),
		"advise_ms", time.Since(beforeAdvice).Milliseconds(), "advised", advised, "deduplicated", duplicate,
		"prefix_bytes", prefix, "located", offset > 0 && offset < info.Size(), "bytes", length, "grid_ms", stepMS)
	if kind == "read" {
		service.resumeIndexes.persist(ctx, index)
	}
	return advised && (startMS == 0 || offset > 0)
}

// A detail-page hint can cover only the beginning of the active window.
// Extend that window without resubmitting its prefix or skipping a gap.
func (e *resumeIndex) missingOpening(start, length int64) sourceRange {
	e.advisedMu.Lock()
	defer e.advisedMu.Unlock()
	if time.Since(e.advisedAt) < 30*time.Second && start >= e.advisedStart && start < e.advisedEnd {
		skip := min(length, e.advisedEnd-start)
		return sourceRange{start + skip, length - skip}
	}
	return sourceRange{start, length}
}

func (e *resumeIndex) advise(ctx context.Context, file *os.File, start, length int64, warmHeader bool) (bool, bool) {
	missing := e.missingOpening(start, length)
	if missing.length == 0 {
		return true, true
	}
	advise := func(off, n int64) error { return sourceroot.AdvisePlaybackRange(file, off, n) }
	var header sync.WaitGroup
	if len(e.offsets) > 0 {
		header.Go(func() {
			// FFmpeg probes the first packets even on a distant resume.
			// Read those alongside the actual seek, including tail-moov files.
			for _, r := range e.probeRanges(start, length, warmHeader) {
				if ctx.Err() != nil {
					return
				}
				if !adviseChunks(ctx, r.start, r.length, advise) {
					return
				}
			}
		})
	}
	defer header.Wait()
	if !adviseChunks(ctx, missing.start, missing.length, advise) {
		return false, false
	}
	e.advisedMu.Lock()
	e.advisedAt, e.advisedStart, e.advisedEnd = time.Now(), start, start+length
	e.advisedMu.Unlock()
	return true, false
}

// Prime the first streaming window on the already-open startup descriptor.
// Only validated indexes can grow to the follower window. When a prior
// probe found no index, byte zero is still known for a start from the
// beginning. Keep the same bounded prefix as a cold probe in that case.
func (e *resumeIndex) startupRange(ms, offset, step, prefix int64, follow bool) (int64, int64) {
	start, length := e.openingRange(e.info.Size(), ms, offset, step+500)
	if ms == 0 && offset == 0 && len(e.offsets) == 0 {
		length = max(length, min(prefix, e.info.Size(), 12<<20))
	}
	if follow && e.valid() {
		window := e.aheadRange(ms, 0)
		// Keep the interleaved audio margin inside the same byte budget.
		budget := int64(sourceWindowBytes)
		if window.length > sourceWindowBytes {
			budget = maxSeekWindowBytes
		}
		length = max(length, min(budget, window.start+window.length-start))
	}
	return start, length
}

// Cover interleaved audio and the first output segment from its preceding
// keyframe. Sparse GOPs and the final segment are still bounded.
func (e *resumeIndex) openingRange(size, startMS, offset, stepMS int64) (int64, int64) {
	start, length := playbackReadRange(size, offset)
	if e == nil || offset <= 0 || offset >= size {
		return start, length
	}
	i := sort.Search(len(e.times), func(i int) bool { return e.times[i] >= startMS && e.times[i]-startMS >= stepMS })
	end := size
	if i < len(e.offsets) {
		end = e.offsets[i]
	}
	if end > offset && end <= size {
		length = max(length, min(12<<20, end-start))
	}
	return start, length
}

func playbackReadRange(size, offset int64) (int64, int64) {
	if size <= 0 {
		return 0, 0
	}
	if offset <= 0 || offset >= size {
		return 0, min(2<<20, size)
	}
	// Include nearby interleaved audio. Zero length would advise through EOF.
	start := max(int64(0), offset-(256<<10))
	return start, min(4<<20, size-start)
}
