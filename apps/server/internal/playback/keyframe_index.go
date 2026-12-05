package playback

import (
	"bufio"
	"context"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

// The keyframe index of a copied source (vod.go): the times of its video
// keyframes as FFmpeg's copy sees them, from the start (ms, rounded down).
// MP4 and MOV indexes come from the moov box (keyframe_mp4.go), read while
// the caller waits. Other containers up to keyframeFullReadMax are read whole
// by FFmpeg in the background, one file at a time, for the sessions after:
// skipping non-key packets (-discard nokey) shifts keyframe times. Indexes
// are kept in memory per file version; a failed read for
// keyframeFailureTTL, an index a run disagreed with until the file changes.
// A background read starts only once a viewer loads the session
// (DemandTracker.OnViewed): a client's warm session only probes its master.

const (
	// keyframeIndexTimeout bounds one whole read (and the I/O it costs).
	keyframeIndexTimeout = 30 * time.Second
	// keyframeFailureTTL is how long a failed read is not retried.
	keyframeFailureTTL = 30 * time.Minute
	// keyframeIndexEntries bounds the files indexed in memory.
	keyframeIndexEntries = 64
	// keyframeMinAverageMS: denser keyframes (all-intra) keep EVENT, as a
	// run would write a fragment per frame.
	keyframeMinAverageMS = 250
	// keyframeIndexMax bounds one index (about 28 hours at 1 s).
	keyframeIndexMax = 100_000
	// keyframeFullReadMax is the largest non-MP4 file read whole for an
	// index; larger ones keep EVENT.
	keyframeFullReadMax = 8 << 30
)

// keyframeEntry is one file's index; its fields are set before done closes.
type keyframeEntry struct {
	done      chan struct{}
	keyframes []int64
	ok        bool
	failedAt  time.Time
	// unusable is set once a run's fragments disagreed with the index.
	unusable atomic.Bool
}

// keyframeCache holds the newest keyframeIndexEntries indexes.
type keyframeCache struct {
	mu      sync.Mutex
	entries map[string]*keyframeEntry
	order   []string
	// fullRead is the single background full read's slot.
	fullRead sync.Mutex
}

// storeLocked adds entry for key, dropping the oldest beyond the bound.
func (cache *keyframeCache) storeLocked(key string, entry *keyframeEntry) {
	if cache.entries == nil {
		cache.entries = map[string]*keyframeEntry{}
	}
	if _, known := cache.entries[key]; !known {
		cache.order = append(cache.order, key)
	}
	cache.entries[key] = entry
	if len(cache.order) > keyframeIndexEntries {
		delete(cache.entries, cache.order[0])
		cache.order = cache.order[1:]
	}
}

// forget drops key's entry if it is still entry.
func (cache *keyframeCache) forget(key string, entry *keyframeEntry) {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	if cache.entries[key] == entry {
		delete(cache.entries, key)
		cache.order = slices.DeleteFunc(cache.order, func(known string) bool { return known == key })
	}
}

// sourceKeyframes is input's usable keyframe index, or nil. An MP4 or MOV
// file's is read now; with readWhole another container's read starts in the
// background (bounded by ctx), for later sessions.
func (service *DeliveryService) sourceKeyframes(ctx context.Context, input string, readWhole bool) *keyframeEntry {
	info, err := os.Stat(input)
	if err != nil {
		return nil
	}
	key := fmt.Sprintf("%s\x00%d\x00%d", input, info.Size(), info.ModTime().UnixNano())
	cache := &service.keyframes
	cache.mu.Lock()
	if entry := cache.entries[key]; entry != nil {
		select {
		case <-entry.done:
			if entry.ok || time.Since(entry.failedAt) < keyframeFailureTTL {
				cache.mu.Unlock()
				if !entry.ok || entry.unusable.Load() {
					return nil
				}
				return entry
			}
		default:
			cache.mu.Unlock()
			return nil
		}
	}
	cache.mu.Unlock()
	if keyframes, isMP4, ok := readMP4Keyframes(ctx, input); isMP4 {
		if ctx.Err() != nil {
			return nil
		}
		entry := finishedKeyframes(keyframes, ok)
		cache.mu.Lock()
		cache.storeLocked(key, entry)
		cache.mu.Unlock()
		if !ok {
			return nil
		}
		return entry
	}
	if !readWhole || info.Size() > keyframeFullReadMax || !cache.fullRead.TryLock() {
		return nil
	}
	entry := &keyframeEntry{done: make(chan struct{})}
	cache.mu.Lock()
	cache.storeLocked(key, entry)
	cache.mu.Unlock()
	go func() {
		defer cache.fullRead.Unlock()
		readCtx, cancel := context.WithTimeout(ctx, keyframeIndexTimeout)
		defer cancel()
		entry.keyframes, entry.ok = service.readPacketKeyframes(readCtx, input)
		entry.failedAt = time.Now()
		close(entry.done)
		// A read the session ended is not a failure: the next one reads again.
		if !entry.ok && ctx.Err() != nil {
			cache.forget(key, entry)
		}
	}()
	return nil
}

// finishedKeyframes is a read's entry.
func finishedKeyframes(keyframes []int64, ok bool) *keyframeEntry {
	entry := &keyframeEntry{done: make(chan struct{}), keyframes: keyframes, ok: ok, failedAt: time.Now()}
	close(entry.done)
	return entry
}

// readPacketKeyframes reads every video packet of input for its keyframes.
func (service *DeliveryService) readPacketKeyframes(ctx context.Context, input string) ([]int64, bool) {
	command := mediaexec.FFmpeg(ctx, service.config.FFmpegPath, "-hide_banner", "-loglevel", "error", "-nostdin",
		"-i", input, "-map", "0:v:0", "-c", "copy", "-f", "framecrc", "-")
	stdout, err := command.StdoutPipe()
	if err != nil || command.Start() != nil {
		return nil, false
	}
	keyframes, ok := parseKeyframeCRC(stdout)
	if !ok {
		_ = command.Process.Kill()
	}
	return keyframes, command.Wait() == nil && ok
}

// parseKeyframeCRC reads FFmpeg framecrc output: "#tb 0: num/den", then per
// packet "0, dts, pts, duration, size, crc" and optional fields: "F=0xflags"
// for a packet that is not just a keyframe (no F= is a key), "S=n" side data.
func parseKeyframeCRC(output interface{ Read([]byte) (int, error) }) ([]int64, bool) {
	var num, den int64
	var keyframes []int64
	scanner := bufio.NewScanner(output)
	for scanner.Scan() {
		line := scanner.Text()
		if rest, ok := strings.CutPrefix(line, "#tb 0: "); ok {
			n, d, found := strings.Cut(strings.TrimSpace(rest), "/")
			num, _ = strconv.ParseInt(n, 10, 64)
			den, _ = strconv.ParseInt(d, 10, 64)
			if !found || num <= 0 || den <= 0 {
				return nil, false
			}
			continue
		}
		fields := strings.Split(line, ",")
		if strings.HasPrefix(line, "#") || len(fields) < 6 || strings.TrimSpace(fields[0]) != "0" {
			continue
		}
		key := true
		for _, field := range fields[6:] {
			if flags, found := strings.CutPrefix(strings.TrimSpace(field), "F=0x"); found {
				value, err := strconv.ParseInt(flags, 16, 64)
				key = err == nil && value&1 != 0
			}
		}
		if !key {
			continue
		}
		pts, err := strconv.ParseInt(strings.TrimSpace(fields[2]), 10, 64)
		if err != nil || den == 0 || pts < 0 || len(keyframes) == keyframeIndexMax {
			return nil, false
		}
		keyframes = append(keyframes, pts*num*1000/den)
	}
	return keyframes, scanner.Err() == nil && len(keyframes) > 0
}
