package playback

import (
	"context"
	"encoding/binary"
	"io"
	"log/slog"
	"os"
	"sort"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
)

// mp4ResumeOffset only guides read-ahead. FFmpeg still seeks on its own.
// Limit speculative index reads and skip unsupported layouts without probing.
func mp4ResumeOffset(ctx context.Context, file io.ReaderAt, startMS int64) int64 {
	if startMS <= 0 || ctx.Err() != nil {
		return 0
	}
	moov, _ := findMoov(file, 8<<20, 16)
	if moov == nil || ctx.Err() != nil {
		return 0
	}
	times, track := mp4KeyframesFromMoov(ctx, moov)
	if track == nil || !sort.SliceIsSorted(times, func(i, j int) bool { return times[i] < times[j] }) {
		return 0
	}
	i := sort.Search(len(times), func(i int) bool { return times[i] > startMS }) - 1
	if i < 0 {
		return 0
	}
	return mp4SampleOffset(track.stbl, track.sync[i])
}

// stsc describes runs of chunks with the same sample count. Both chunk
// and sample numbers start at one, unlike the table offsets below.
func mp4SampleOffset(stbl []byte, sample uint32) int64 {
	runs, _ := mp4Child(stbl, "stsc")
	if len(runs) < 20 || uint64(binary.BigEndian.Uint32(runs[4:]))*12 != uint64(len(runs)-8) || binary.BigEndian.Uint32(runs[8:]) != 1 || sample == 0 {
		return 0
	}
	offsets, ok := mp4Child(stbl, "stco")
	width := 4
	if !ok {
		offsets, _ = mp4Child(stbl, "co64")
		width = 8
	}
	if len(offsets) < 8 || uint64(binary.BigEndian.Uint32(offsets[4:]))*uint64(width) != uint64(len(offsets)-8) {
		return 0
	}
	chunks := uint64((len(offsets) - 8) / width)
	remaining := uint64(sample - 1)
	for run := runs[8:]; len(run) > 0; run = run[12:] {
		first := uint64(binary.BigEndian.Uint32(run))
		per := uint64(binary.BigEndian.Uint32(run[4:]))
		next := chunks + 1
		if len(run) > 12 {
			next = uint64(binary.BigEndian.Uint32(run[12:]))
		}
		if first == 0 || next <= first || next > chunks+1 || per == 0 {
			return 0
		}
		if remaining/per >= next-first {
			remaining -= (next - first) * per
			continue
		}
		chunk := first - 1 + remaining/per
		entry := offsets[8+chunk*uint64(width):]
		var base uint64
		if width == 4 {
			base = uint64(binary.BigEndian.Uint32(entry))
		} else {
			base = binary.BigEndian.Uint64(entry)
		}
		sizes, _ := mp4Child(stbl, "stsz")
		if len(sizes) < 12 || binary.BigEndian.Uint32(sizes[8:]) < sample {
			return 0
		}
		within := remaining % per
		extra := within * uint64(binary.BigEndian.Uint32(sizes[4:]))
		if binary.BigEndian.Uint32(sizes[4:]) == 0 {
			if uint64(len(sizes)-12) < 4*uint64(sample) {
				return 0
			}
			for i := uint64(sample-1) - within; i < uint64(sample-1); i++ {
				extra += uint64(binary.BigEndian.Uint32(sizes[12+4*i:]))
			}
		}
		if base == 0 || base+extra < base || int64(base+extra) < 0 {
			return 0
		}
		return int64(base + extra)
	}
	return 0
}

// Read the keyframe index before advising any media. A cold header hint
// can itself block on Ceph and delay the range FFmpeg actually needs.
func hintPlaybackStart(ctx context.Context, file *os.File, size, startMS int64, sessionID string, hinted time.Time) {
	beforeIndex := time.Now()
	offset := mp4ResumeOffset(ctx, file, startMS)
	beforeAdvice := time.Now()
	start, length := playbackReadRange(size, offset)
	if ctx.Err() != nil || length == 0 {
		return
	}
	err := sourceroot.AdvisePlaybackRange(file, start, length)
	slog.Info("playback Ceph read ahead", "session_id", sessionID,
		"open_ms", beforeIndex.Sub(hinted).Milliseconds(),
		"resume_index_ms", beforeAdvice.Sub(beforeIndex).Milliseconds(),
		"advise_ms", time.Since(beforeAdvice).Milliseconds(), "advised", err == nil,
		"located", offset > 0 && offset < size)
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
