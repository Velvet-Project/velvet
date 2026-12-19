package playback

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"math"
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

type resumeIndexCache struct {
	mu      sync.Mutex
	entries []*resumeIndex // most recently used first
}

type resumeIndex struct {
	info           os.FileInfo
	ready          chan struct{}
	aborted        bool
	times, offsets []int64
}

func (c *resumeIndexCache) lookupLocked(info os.FileInfo) *resumeIndex {
	for i, e := range c.entries {
		if info.Size() == e.info.Size() && info.ModTime().Equal(e.info.ModTime()) && os.SameFile(info, e.info) {
			copy(c.entries[1:i+1], c.entries[:i])
			c.entries[0] = e
			return e
		}
	}
	return nil
}

func (c *resumeIndexCache) contains(info os.FileInfo) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookupLocked(info) != nil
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

// The Ceph hint descriptor uses random access. Overlap large moov reads
// without fetching beyond the box or opening additional descriptors. The
// two hint slots bound this to eight outstanding reads across the service.
func readIndexRange(ctx context.Context, file io.ReaderAt, p []byte, off int64) (int, error) {
	if len(p) <= 512<<10 || off < 0 || off > math.MaxInt64-int64(len(p)) {
		return file.ReadAt(p, off)
	}
	const workers = 4
	var wg sync.WaitGroup
	var results [workers]struct {
		n   int
		err error
	}
	chunk := max(512<<10, (len(p)+workers-1)/workers)
	for start := 0; start < len(p); start += chunk {
		part := p[start:min(start+chunk, len(p))]
		result := &results[start/chunk]
		wg.Go(func() {
			if err := ctx.Err(); err != nil {
				result.err = err
				return
			}
			result.n, result.err = file.ReadAt(part, off+int64(start))
		})
	}
	wg.Wait()
	n := 0
	for _, result := range results {
		n += result.n
		if result.err != nil {
			return n, result.err
		}
	}
	return n, nil
}

// Coalesce detail and active reads. No filesystem work under the lock.
func (c *resumeIndexCache) read(ctx context.Context, file io.ReaderAt, info os.FileInfo) (*resumeIndex, bool) {
	retry := true
lookup:
	c.mu.Lock()
	if e := c.lookupLocked(info); e != nil {
		c.mu.Unlock()
		select {
		case <-e.ready:
			// A replacement seek can outlive the request that started the read.
			if e.aborted && retry && ctx.Err() == nil {
				retry = false
				goto lookup
			}
			return e, e.times != nil
		case <-ctx.Done():
			return nil, false
		}
	}
	e := &resumeIndex{info: info, ready: make(chan struct{})}
	if len(c.entries) == resumeIndexLimit {
		c.entries = c.entries[:resumeIndexLimit-1]
	}
	c.entries = slices.Insert(c.entries, 0, e)
	c.mu.Unlock()
	reader := resumeReader{ctx: ctx, file: file}
	moov, _ := findMoov(&reader, 8<<20, 16)
	if moov != nil && ctx.Err() == nil {
		times, track := mp4KeyframesFromMoov(ctx, moov)
		if track != nil && slices.IsSorted(times) {
			if offsets := mp4SampleOffsets(ctx, track.stbl, track.sync); offsets != nil {
				e.times, e.offsets = times, offsets
			}
		}
	}
	if reader.failed || ctx.Err() != nil {
		e.aborted = true
		c.mu.Lock()
		c.entries = slices.DeleteFunc(c.entries, func(entry *resumeIndex) bool { return entry == e })
		c.mu.Unlock()
	}
	close(e.ready)
	return e, false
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

// Read the keyframe index before advising any media. A cold header hint
// can itself block on Ceph and delay the range FFmpeg actually needs.
func (service *DeliveryService) hintPlaybackStart(ctx context.Context, file *os.File, info os.FileInfo, startMS int64, sessionID string, hinted time.Time) bool {
	beforeIndex := time.Now()
	size := info.Size()
	var index *resumeIndex
	var reused bool
	if startMS > 0 && ctx.Err() == nil {
		index, reused = service.resumeIndexes.read(ctx, file, info)
	}
	offset := index.offset(startMS)
	beforeAdvice := time.Now()
	start, length := index.openingRange(size, startMS, offset)
	if ctx.Err() != nil || length == 0 {
		return false
	}
	err := sourceroot.AdvisePlaybackRange(file, start, length)
	slog.Info("playback Ceph read ahead", "session_id", sessionID,
		"open_ms", beforeIndex.Sub(hinted).Milliseconds(),
		"resume_index_reused", reused, "resume_index_ms", beforeAdvice.Sub(beforeIndex).Milliseconds(),
		"advise_ms", time.Since(beforeAdvice).Milliseconds(), "advised", err == nil,
		"located", offset > 0 && offset < size)
	return err == nil && (startMS == 0 || offset > 0)
}

// A high-rate resume may decode from well before the requested frame.
// Use the next indexed keyframe to cover the seek and first second, with
// a hard cap per worker even on sparse indexes or enormous source files.
func (e *resumeIndex) openingRange(size, startMS, offset int64) (int64, int64) {
	start, length := playbackReadRange(size, offset)
	if e == nil || offset <= 0 || offset >= size {
		return start, length
	}
	i := sort.Search(len(e.times), func(i int) bool { return e.times[i] >= startMS+1000 })
	if i < len(e.offsets) && e.offsets[i] > offset && e.offsets[i] <= size {
		length = max(length, min(12<<20, e.offsets[i]-start))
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
