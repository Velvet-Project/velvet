package playback

import (
	"context"
	"encoding/binary"
	"io"
	"os"
)

// MP4 and MOV keyframe indexes come from the moov box alone (no media
// reads): the first video track's sync samples (stss) at their presentation
// times (stts decode times plus ctts offsets), shifted by its edit list as
// FFmpeg's demuxer does, from the earliest audio or video track's start.

const (
	// mp4MoovMax bounds the moov box read.
	mp4MoovMax = 64 << 20
	// mp4StartSamples are the samples a track's first presentation is read from.
	mp4StartSamples = 16
)

// mp4TopLevel are the box types an MP4 or MOV file starts with.
var mp4TopLevel = map[string]bool{"ftyp": true, "moov": true, "mdat": true, "free": true, "skip": true,
	"wide": true, "pnot": true, "uuid": true}

// mp4Runs are a sample table's (count, value) runs.
type mp4Runs struct {
	counts []uint64
	values []int64
}

// mp4Track is what an index needs of one track.
type mp4Track struct {
	stbl        []byte
	handler     string
	scale       int64
	stts, ctts  mp4Runs
	sync        []uint32
	syncGrouped bool
	// empty (movie ticks) and media (track ticks) are the edit list's empty
	// edits and media time; shift is empty in track ticks minus media.
	empty, media, shift int64
}

// readMP4Keyframes is input's keyframe index from its moov. isMP4 reports an
// MP4 or MOV file; ok an index (false for fragmented files and tables FFmpeg
// may read differently).
func readMP4Keyframes(ctx context.Context, input string) (keyframes []int64, isMP4, ok bool) {
	file, err := os.Open(input)
	if err != nil {
		return nil, false, false
	}
	defer file.Close()
	moov, isMP4 := findMoov(file, mp4MoovMax, 1024)
	if moov == nil {
		return nil, isMP4, false
	}
	keyframes, video := mp4KeyframesFromMoov(ctx, moov)
	return keyframes, true, video != nil
}

// findMoov reads the top-level moov box, wherever it is.
func findMoov(file io.ReaderAt, maxBytes int64, maxBoxes int) ([]byte, bool) {
	return findMoovAt(file, maxBytes, maxBoxes, nil)
}
func findMoovAt(file io.ReaderAt, maxBytes int64, maxBoxes int, found func(int64, int64)) ([]byte, bool) {
	header := make([]byte, 16)
	for offset, index := int64(0), 0; index < maxBoxes; index++ {
		if _, err := file.ReadAt(header[:8], offset); err != nil {
			return nil, index > 0
		}
		size, kind, length := int64(binary.BigEndian.Uint32(header)), string(header[4:8]), int64(8)
		if index == 0 && !mp4TopLevel[kind] {
			return nil, false
		}
		if size == 1 {
			if _, err := file.ReadAt(header[8:16], offset+8); err != nil {
				return nil, true
			}
			size, length = int64(binary.BigEndian.Uint64(header[8:])), 16
		}
		if kind == "moov" {
			if size == 0 || size < length || size-length > maxBytes {
				return nil, true
			}
			if found != nil {
				found(offset, size)
			}
			moov := make([]byte, size-length)
			if _, err := file.ReadAt(moov, offset+length); err != nil {
				return nil, true
			}
			return moov, true
		}
		if size < length {
			return nil, true
		}
		offset += size
	}
	return nil, true
}

// mp4KeyframesFromMoov lists the first video track's keyframes in ms from
// the file's start, rounded down as FFmpeg's packet times are.
func mp4KeyframesFromMoov(ctx context.Context, moov []byte) ([]int64, *mp4Track) {
	boxes, err := mp4Children(moov)
	if err != nil {
		return nil, nil
	}
	var movieScale int64
	var tracks []mp4Track
	for _, box := range boxes {
		switch box.kind {
		case "mvex":
			return nil, nil
		case "mvhd":
			scale, err := mdhdTimescale(box.payload)
			if err != nil || scale == 0 {
				return nil, nil
			}
			movieScale = int64(scale)
		case "trak":
			if track, ok := parseMP4Track(box.payload); ok {
				tracks = append(tracks, track)
			}
		}
	}
	// FFmpeg's start: the earliest track's, through microseconds.
	var video *mp4Track
	startUS, started := int64(0), false
	for index := range tracks {
		track := &tracks[index]
		if track.handler != "vide" && track.handler != "soun" {
			continue
		}
		if track.handler == "vide" && video == nil {
			video = track
		}
		if movieScale == 0 {
			return nil, nil
		}
		empty := roundedScale(track.empty, track.scale, movieScale)
		track.shift = empty - track.media
		first, cursor := int64(-1), track.cursor()
		for sample := range uint64(mp4StartSamples) {
			if pts, ok := cursor.presentation(sample); ok && (first < 0 || pts < first) {
				first = pts
			}
		}
		if first < 0 {
			continue
		}
		// Samples before the media time are not presented.
		if us := roundedScale(max(first, empty), 1_000_000, track.scale); !started || us < startUS {
			startUS, started = us, true
		}
	}
	if video == nil || len(video.sync) == 0 || video.syncGrouped || len(video.sync) > keyframeIndexMax {
		return nil, nil
	}
	offset, cursor := roundedScale(startUS, video.scale, 1_000_000), video.cursor()
	keyframes := make([]int64, 0, len(video.sync))
	for index, sample := range video.sync {
		if index%4096 == 0 && ctx.Err() != nil {
			return nil, nil
		}
		// One forward pass: sync samples must rise.
		if sample == 0 || index > 0 && sample <= video.sync[index-1] {
			return nil, nil
		}
		pts, ok := cursor.presentation(uint64(sample) - 1)
		if !ok || pts-offset < 0 {
			return nil, nil
		}
		keyframes = append(keyframes, (pts-offset)*1000/video.scale)
	}
	return keyframes, video
}

// parseMP4Track reads a trak's handler, timescale and sample tables.
func parseMP4Track(trak []byte) (mp4Track, bool) {
	hdlr, ok := mp4Path(trak, "mdia", "hdlr")
	mdhd, found := mp4Path(trak, "mdia", "mdhd")
	stbl, tables := mp4Path(trak, "mdia", "minf", "stbl")
	if !ok || !found || !tables || len(hdlr) < 12 {
		return mp4Track{}, false
	}
	scale, err := mdhdTimescale(mdhd)
	if err != nil || scale == 0 {
		return mp4Track{}, false
	}
	track := mp4Track{stbl: stbl, handler: string(hdlr[8:12]), scale: int64(scale)}
	stts, ok := mp4Child(stbl, "stts")
	if track.stts, ok = parseMP4Runs(stts, ok); !ok {
		return mp4Track{}, false
	}
	if ctts, present := mp4Child(stbl, "ctts"); present {
		if track.ctts, ok = parseMP4Runs(ctts, true); !ok {
			return mp4Track{}, false
		}
	}
	if stss, present := mp4Child(stbl, "stss"); present && len(stss) >= 8 {
		count := int(binary.BigEndian.Uint32(stss[4:]))
		if count > (len(stss)-8)/4 {
			return mp4Track{}, false
		}
		for index := range count {
			track.sync = append(track.sync, binary.BigEndian.Uint32(stss[8+4*index:]))
		}
	}
	// Sample groups can mark more keyframes for FFmpeg than stss lists.
	children, _ := mp4Children(stbl)
	for _, child := range children {
		if (child.kind == "sbgp" || child.kind == "sgpd") && len(child.payload) >= 8 {
			if grouping := string(child.payload[4:8]); grouping == "rap " || grouping == "sync" {
				track.syncGrouped = true
			}
		}
	}
	if elst, present := mp4Path(trak, "edts", "elst"); present && !track.readEdits(elst) {
		return mp4Track{}, false
	}
	return track, true
}

// readEdits reads empty edits then one media edit at normal rate; other edit
// lists cut or repeat media, which the index does not follow.
func (track *mp4Track) readEdits(elst []byte) bool {
	if len(elst) < 8 {
		return false
	}
	entry, count := 12, int(binary.BigEndian.Uint32(elst[4:]))
	if elst[0] == 1 {
		entry = 20
	}
	if count > (len(elst)-8)/entry {
		return false
	}
	media := false
	for index := range count {
		at := elst[8+entry*index:]
		var duration, time int64
		if entry == 20 {
			duration, time = int64(binary.BigEndian.Uint64(at)), int64(binary.BigEndian.Uint64(at[8:]))
		} else {
			duration, time = int64(binary.BigEndian.Uint32(at)), int64(int32(binary.BigEndian.Uint32(at[4:])))
		}
		switch {
		case media:
			return false
		case time == -1:
			track.empty += duration
		case time < 0 || binary.BigEndian.Uint32(at[entry-4:]) != 1<<16:
			return false
		default:
			track.media, media = time, true
		}
	}
	return true
}

// parseMP4Runs reads an stts or ctts box (offsets signed, as FFmpeg reads them).
func parseMP4Runs(box []byte, ok bool) (mp4Runs, bool) {
	if !ok || len(box) < 8 {
		return mp4Runs{}, false
	}
	count := int(binary.BigEndian.Uint32(box[4:]))
	if count > (len(box)-8)/8 {
		return mp4Runs{}, false
	}
	runs := mp4Runs{counts: make([]uint64, count), values: make([]int64, count)}
	for index := range count {
		runs.counts[index] = uint64(binary.BigEndian.Uint32(box[8+8*index:]))
		runs.values[index] = int64(int32(binary.BigEndian.Uint32(box[12+8*index:])))
	}
	return runs, true
}

// runCursor walks a table's runs forward.
type runCursor struct {
	runs mp4Runs
	run  int
	// first is the run's first sample; before the sum of every earlier one.
	first  uint64
	before int64
}

// at is sample's value and the sum of every earlier sample's; samples must
// not go back.
func (cursor *runCursor) at(sample uint64) (value, before int64, ok bool) {
	for cursor.run < len(cursor.runs.counts) && sample >= cursor.first+cursor.runs.counts[cursor.run] {
		cursor.before += int64(cursor.runs.counts[cursor.run]) * cursor.runs.values[cursor.run]
		cursor.first += cursor.runs.counts[cursor.run]
		cursor.run++
	}
	if cursor.run == len(cursor.runs.counts) || sample < cursor.first {
		return 0, 0, false
	}
	value = cursor.runs.values[cursor.run]
	return value, cursor.before + int64(sample-cursor.first)*value, true
}

// trackCursor reads a track's presentation times forward.
type trackCursor struct {
	stts, ctts runCursor
	shift      int64
}

func (track *mp4Track) cursor() *trackCursor {
	return &trackCursor{stts: runCursor{runs: track.stts}, ctts: runCursor{runs: track.ctts}, shift: track.shift}
}

// presentation is sample's (0-based) presentation time in track ticks after
// the edit list.
func (cursor *trackCursor) presentation(sample uint64) (int64, bool) {
	_, decode, ok := cursor.stts.at(sample)
	if !ok {
		return 0, false
	}
	offset := int64(0)
	if len(cursor.ctts.runs.counts) > 0 {
		if offset, _, ok = cursor.ctts.at(sample); !ok {
			return 0, false
		}
	}
	return decode + offset + cursor.shift, true
}

// roundedScale is value*to/from rounded to the nearest, as FFmpeg rescales.
func roundedScale(value, to, from int64) int64 {
	if value < 0 {
		return -roundedScale(-value, to, from)
	}
	return (value*to + from/2) / from
}
