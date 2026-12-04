package playback

import (
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
)

// An I-frame playlist lets system players (AVPlayer) show scrub thumbnails.
// It points byte ranges at the first keyframe of each existing segment: no
// extra encode. Any parse failure omits it; playback never depends on it.

const (
	iframeInitMaxBytes = 4 << 20
	iframeMoofMaxBytes = 1 << 20
	sampleNonSync      = 0x00010000
)

var errIFrameUnsupported = errors.New("segment has no usable leading keyframe")

// iframeTrack is the video track of an init segment.
type iframeTrack struct {
	trackID                   uint32
	codecs                    string
	videoRange, supplemental  string
	width, height             int
	defaultSize, defaultFlags uint32
	hasDefaultFlags           bool
	err                       error
}

// iframeSpan is the byte range of a segment's leading keyframe.
type iframeSpan struct {
	offset, length int64
	err            error
}

// initInfo is what the master needs from an init segment.
type initInfo struct {
	// codecs lists every track's codec, video first. Empty when any track
	// is unknown: a partial list would make players drop the rest.
	codecs                   string
	videoRange, supplemental string
	width, height            int
	video                    iframeTrack
}

// iframeIndex caches parsed inits and segments by stage name, so a growing
// playlist reads each file once. A nil index caches nothing.
type iframeIndex struct {
	inits    map[string]initInfo
	segments map[string]iframeSpan
}

func newIFrameIndex() *iframeIndex {
	return &iframeIndex{inits: map[string]initInfo{}, segments: map[string]iframeSpan{}}
}

func (index *iframeIndex) init(path, name string) initInfo {
	if index != nil {
		if info, ok := index.inits[name]; ok {
			return info
		}
	}
	info := parseInit(path)
	if index != nil {
		index.inits[name] = info
	}
	return info
}

// streamAttrs are the master's variant attributes, from every init it names.
type streamAttrs struct {
	codecs, videoRange, supplemental string
	width, height                    int
}

// streamAttributes keeps codecs only if all inits are known and agree; the range only if all inits share one.
func streamAttributes(root string, inits map[int]string, index *iframeIndex) streamAttrs {
	var attrs streamAttrs
	known, first := true, true
	for _, name := range inits {
		info := index.init(filepath.Join(root, name), name)
		switch {
		case first:
			attrs.videoRange = info.videoRange
		case info.videoRange != attrs.videoRange:
			attrs.videoRange = ""
		}
		if info.codecs == "" || !first && (info.codecs != attrs.codecs || info.supplemental != attrs.supplemental) {
			known = false
		}
		if known {
			attrs.codecs, attrs.supplemental = info.codecs, info.supplemental
			attrs.width, attrs.height = max(attrs.width, info.width), max(attrs.height, info.height)
		}
		first = false
	}
	if !known {
		return streamAttrs{videoRange: attrs.videoRange}
	}
	return attrs
}

// streamInf is the master's line for the media playlist: codecs, supplemental codecs and resolution need complete codecs; the range does not.
func streamInf(peak, average int64, attrs streamAttrs, subtitles bool) string {
	line := fmt.Sprintf("#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d", peak, average)
	if attrs.codecs != "" {
		line += ",CODECS=\"" + attrs.codecs + "\""
		if attrs.supplemental != "" {
			line += ",SUPPLEMENTAL-CODECS=\"" + attrs.supplemental + "\""
		}
		if attrs.width > 0 && attrs.height > 0 {
			line += fmt.Sprintf(",RESOLUTION=%dx%d", attrs.width, attrs.height)
		}
	}
	if attrs.videoRange != "" {
		line += ",VIDEO-RANGE=" + attrs.videoRange
	}
	if subtitles {
		line += ",SUBTITLES=\"subs\""
	}
	return line + "\n"
}

// iframeFits reports whether the I-frame line says nothing the stream line
// does not: Media3 keeps only the most detailed video variants.
func iframeFits(variant iframeVariant, codecs string, width, height int, videoRange string) bool {
	if codecs == "" || variant.width != width || variant.height != height || variant.videoRange != videoRange {
		return false
	}
	for _, codec := range strings.Split(codecs, ",") {
		if codec == variant.codecs {
			return true
		}
	}
	return false
}

func (index *iframeIndex) segment(path, name string, track iframeTrack) iframeSpan {
	if index != nil {
		if span, ok := index.segments[name]; ok {
			return span
		}
	}
	span, err := parseIFrameSegment(path, track)
	span.err = err
	if index != nil {
		index.segments[name] = span
	}
	return span
}

// iframeVariant is a built I-frame playlist and its master attributes.
type iframeVariant struct {
	body          string
	peak, average int64
	codecs        string
	videoRange    string
	width, height int
}

// buildIFramePlaylist derives the I-frame playlist from a rewritten media
// playlist. inits and segments map line indexes to stage file names.
//
// It lists real segments only, from the first: AVFoundation loads the
// EXT-X-GAP entries of an I-frame playlist anyway, and a 404 there fails the
// item. A gap (an offset session's placeholders) ends the list, without
// ENDLIST; an offset session therefore has none until its gaps are gone.
func buildIFramePlaylist(root string, lines []string, inits, segments map[int]string,
	index *iframeIndex) (iframeVariant, error) {
	var variant iframeVariant
	var track iframeTrack
	haveTrack := false
	out := make([]string, 0, len(lines)+len(segments))
	duration, totalDuration, totalBytes := 0.0, 0.0, int64(0)
	pending := -1 // the index in out of the EXTINF awaiting its segment
	truncated := false
	for i, line := range lines {
		if !truncated && (line == "#EXT-X-GAP" || line != "" && !strings.HasPrefix(line, "#") && segments[i] == "") {
			truncated = true
			if pending >= 0 {
				out = out[:pending]
			}
		}
		if truncated {
			continue
		}
		switch {
		case line == "#EXTM3U":
			// Version 7 covers fMP4, byte ranges and I-frames only.
			out = append(out, line, "#EXT-X-VERSION:7", "#EXT-X-I-FRAMES-ONLY")
		case strings.HasPrefix(line, "#EXT-X-TARGETDURATION:"), strings.HasPrefix(line, "#EXT-X-MEDIA-SEQUENCE:"),
			strings.HasPrefix(line, "#EXT-X-PLAYLIST-TYPE:"), line == "#EXT-X-DISCONTINUITY",
			line == "#EXT-X-ENDLIST":
			out = append(out, line)
		case strings.HasPrefix(line, "#EXT-X-MAP:"):
			next := index.init(filepath.Join(root, inits[i]), inits[i]).video
			if next.err != nil {
				return variant, next.err
			}
			if haveTrack && next.codecs != track.codecs {
				return variant, errors.New("inits disagree on the video codec")
			}
			if !haveTrack {
				variant.videoRange = next.videoRange
			} else if next.videoRange != variant.videoRange {
				variant.videoRange = "" // the stream line's agreement rule
			}
			track, haveTrack = next, true
			variant.width, variant.height = max(variant.width, next.width), max(variant.height, next.height)
			out = append(out, line)
		case strings.HasPrefix(line, "#EXTINF:"):
			value, err := hlsSegmentDuration(line)
			if err != nil {
				return variant, err
			}
			duration = value
			pending = len(out)
			out = append(out, line)
		case line != "" && !strings.HasPrefix(line, "#"):
			name := segments[i]
			pending = -1
			if !haveTrack || duration <= 0 {
				return variant, errors.New("segment precedes its init or duration")
			}
			span := index.segment(filepath.Join(root, name), name, track)
			if span.err != nil {
				return variant, span.err
			}
			out = append(out, fmt.Sprintf("#EXT-X-BYTERANGE:%d@%d", span.length, span.offset), line)
			totalDuration += duration
			totalBytes += span.length
			variant.peak = max(variant.peak, int64(math.Ceil(float64(span.length*8)/duration)))
			duration = 0
		}
	}
	if truncated {
		// The list grows: it is not a complete VOD playlist.
		out = slices.DeleteFunc(out, func(line string) bool { return line == "#EXT-X-PLAYLIST-TYPE:VOD" })
	}
	if !haveTrack || totalDuration <= 0 || len(out) == 0 || out[0] != "#EXTM3U" {
		return variant, errors.New("media playlist has no I-frames")
	}
	variant.average = int64(math.Ceil(float64(totalBytes*8) / totalDuration))
	variant.codecs = track.codecs
	variant.body = strings.Join(out, "\n") + "\n"
	return variant, nil
}

// iframeStreamInf is the master's line for the I-frame playlist at uri.
func iframeStreamInf(variant iframeVariant, uri string) string {
	line := fmt.Sprintf("#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,CODECS=\"%s\"",
		variant.peak, variant.average, variant.codecs)
	if variant.width > 0 && variant.height > 0 {
		line += fmt.Sprintf(",RESOLUTION=%dx%d", variant.width, variant.height)
	}
	if variant.videoRange != "" {
		line += ",VIDEO-RANGE=" + variant.videoRange
	}
	return line + ",URI=\"" + uri + "\"\n"
}

// mp4Box is one box inside a parsed buffer.
type mp4Box struct {
	kind    string
	start   int // offset of the box header in the buffer
	payload []byte
}

// mp4Children lists the boxes in data.
func mp4Children(data []byte) ([]mp4Box, error) {
	var boxes []mp4Box
	for offset := 0; offset < len(data); {
		if len(data)-offset < 8 {
			return nil, errors.New("truncated box header")
		}
		size := uint64(binary.BigEndian.Uint32(data[offset:]))
		kind := string(data[offset+4 : offset+8])
		header := uint64(8)
		switch size {
		case 0:
			size = uint64(len(data) - offset)
		case 1:
			if len(data)-offset < 16 {
				return nil, errors.New("truncated large box header")
			}
			size, header = binary.BigEndian.Uint64(data[offset+8:]), 16
		}
		if size < header || size > uint64(len(data)-offset) {
			return nil, errors.New("box overruns its parent")
		}
		boxes = append(boxes, mp4Box{kind: kind, start: offset, payload: data[offset+int(header) : offset+int(size)]})
		offset += int(size)
	}
	return boxes, nil
}

func mp4Child(data []byte, kind string) ([]byte, bool) {
	boxes, err := mp4Children(data)
	if err != nil {
		return nil, false
	}
	for _, box := range boxes {
		if box.kind == kind {
			return box.payload, true
		}
	}
	return nil, false
}

func mp4Path(data []byte, kinds ...string) ([]byte, bool) {
	for _, kind := range kinds {
		var ok bool
		if data, ok = mp4Child(data, kind); !ok {
			return nil, false
		}
	}
	return data, true
}

// parseInit reads every track of an init segment: its codecs for the master
// and the video track for the I-frame playlist. Failures fill video.err and
// leave codecs empty; they never fail packaging.
func parseInit(path string) initInfo {
	var info initInfo
	fail := func(err error) initInfo {
		info.codecs, info.videoRange, info.supplemental, info.width, info.height = "", "", "", 0, 0
		info.video.err = err
		return info
	}
	file, err := os.Open(path)
	if err != nil {
		return fail(err)
	}
	defer file.Close()
	data, err := io.ReadAll(io.LimitReader(file, iframeInitMaxBytes+1))
	if err != nil {
		return fail(err)
	}
	if len(data) > iframeInitMaxBytes {
		return fail(errors.New("init segment is too large"))
	}
	moov, ok := mp4Child(data, "moov")
	if !ok {
		return fail(errors.New("init segment has no moov"))
	}
	traks, err := mp4Children(moov)
	if err != nil {
		return fail(err)
	}
	var video, audio []string
	complete := true
	for _, trak := range traks {
		if trak.kind != "trak" {
			continue
		}
		hdlr, ok := mp4Path(trak.payload, "mdia", "hdlr")
		if !ok || len(hdlr) < 12 {
			return fail(errors.New("track has no handler"))
		}
		entry, err := firstSampleEntry(trak.payload)
		if err != nil {
			return fail(err)
		}
		switch string(hdlr[8:12]) {
		case "vide":
			if info.video.trackID != 0 || info.video.err != nil {
				return fail(errors.New("init segment has more than one video track"))
			}
			if info.video, err = parseVideoTrack(trak.payload, entry); err != nil {
				info.video.err = err
				info.videoRange = info.video.videoRange
				complete = false
				continue
			}
			video = append(video, info.video.codecs)
			info.width, info.height = info.video.width, info.video.height
			info.videoRange, info.supplemental = info.video.videoRange, info.video.supplemental
		case "soun":
			codec, err := audioEntryCodecs(entry)
			if err != nil {
				complete = false
				continue
			}
			if !slices.Contains(audio, codec) {
				audio = append(audio, codec)
			}
		default:
			// A track players would not expect from the codecs.
			complete = false
		}
	}
	if complete && len(video)+len(audio) > 0 {
		info.codecs = strings.Join(append(video, audio...), ",")
	} else {
		info.width, info.height, info.supplemental = 0, 0, ""
	}
	if info.video.trackID == 0 && info.video.err == nil {
		info.video.err = errors.New("init segment has no video track")
	}
	if mvex, ok := mp4Child(moov, "mvex"); ok && info.video.err == nil {
		boxes, _ := mp4Children(mvex)
		for _, box := range boxes {
			if box.kind == "trex" && len(box.payload) >= 24 && binary.BigEndian.Uint32(box.payload[4:]) == info.video.trackID {
				info.video.defaultSize = binary.BigEndian.Uint32(box.payload[16:])
				info.video.defaultFlags, info.video.hasDefaultFlags = binary.BigEndian.Uint32(box.payload[20:]), true
			}
		}
	}
	return info
}

// firstSampleEntry is a track's only sample description. Fragmented
// packages carry one per track; more could hide another codec.
func firstSampleEntry(trak []byte) (mp4Box, error) {
	stsd, ok := mp4Path(trak, "mdia", "minf", "stbl", "stsd")
	if !ok || len(stsd) < 8 {
		return mp4Box{}, errors.New("track has no sample description")
	}
	entries, err := mp4Children(stsd[8:])
	if err != nil || len(entries) != 1 {
		return mp4Box{}, errors.New("sample description is invalid")
	}
	return entries[0], nil
}

// parseVideoTrack reads a video track's ID, size and codec string.
func parseVideoTrack(trak []byte, entry mp4Box) (iframeTrack, error) {
	var track iframeTrack
	tkhd, ok := mp4Child(trak, "tkhd")
	if !ok || len(tkhd) < 24 {
		return track, errors.New("video track has no tkhd")
	}
	idOffset := 12
	if tkhd[0] == 1 {
		idOffset = 20
	}
	track.trackID = binary.BigEndian.Uint32(tkhd[idOffset:])
	if len(entry.payload) < 78 {
		return track, errors.New("video sample entry is truncated")
	}
	track.width = int(binary.BigEndian.Uint16(entry.payload[24:]))
	track.height = int(binary.BigEndian.Uint16(entry.payload[26:]))
	track.videoRange = videoRange(entry.kind, entry.payload[78:])
	var err error
	if track.codecs, err = sampleEntryCodecs(entry.kind, entry.payload[78:]); err != nil {
		return track, err
	}
	track.supplemental = supplementalCodecs(entry.kind, entry.payload[78:])
	if track.trackID == 0 {
		return track, errors.New("video track has no ID")
	}
	return track, nil
}

// audioEntryCodecs is the RFC 6381 codec string of an audio sample entry.
// Unknown or encrypted entries return an error.
func audioEntryCodecs(entry mp4Box) (string, error) {
	if len(entry.payload) < 28 {
		return "", errors.New("audio sample entry is truncated")
	}
	// QuickTime sound description versions 1 and 2 are longer.
	header := map[uint16]int{0: 28, 1: 44, 2: 64}[binary.BigEndian.Uint16(entry.payload[8:])]
	if header == 0 || len(entry.payload) < header {
		return "", errors.New("audio sample entry version is unknown")
	}
	switch entry.kind {
	case "ac-3", "ec-3", "Opus", "fLaC", "alac":
		return entry.kind, nil
	case "mp4a":
		esds, ok := mp4Child(entry.payload[header:], "esds")
		if !ok || len(esds) < 4 {
			return "", errors.New("AAC entry has no esds")
		}
		return aacCodecs(esds[4:])
	}
	return "", fmt.Errorf("no codec string for %q audio", entry.kind)
}

// aacCodecs reads mp4a.40.<object type> from an ES descriptor.
func aacCodecs(data []byte) (string, error) {
	invalid := errors.New("esds is invalid")
	// descriptor returns the body of the descriptor with tag at data's start.
	descriptor := func(data []byte, tag byte) ([]byte, bool) {
		if len(data) < 2 || data[0] != tag {
			return nil, false
		}
		// The size is up to four bytes of 7 bits, high bit set to continue.
		size, cursor := 0, 1
		for more := true; more; cursor++ {
			if cursor > 4 || cursor >= len(data) {
				return nil, false
			}
			size, more = size<<7|int(data[cursor]&0x7f), data[cursor]&0x80 != 0
		}
		if size > len(data)-cursor {
			return nil, false
		}
		return data[cursor : cursor+size], true
	}
	es, ok := descriptor(data, 0x03)
	if !ok || len(es) < 3 {
		return "", invalid
	}
	flags, cursor := es[2], 3
	if flags&0x80 != 0 {
		cursor += 2
	}
	if flags&0x40 != 0 {
		if cursor >= len(es) {
			return "", invalid
		}
		cursor += 1 + int(es[cursor])
	}
	if flags&0x20 != 0 {
		cursor += 2
	}
	if cursor > len(es) {
		return "", invalid
	}
	config, ok := descriptor(es[cursor:], 0x04)
	if !ok || len(config) < 13 {
		return "", invalid
	}
	if config[0] != 0x40 {
		return "", fmt.Errorf("no codec string for MPEG-4 object type %#x", config[0])
	}
	specific, ok := descriptor(config[13:], 0x05)
	if !ok || len(specific) < 1 {
		return "", invalid
	}
	objectType := int(specific[0] >> 3)
	if objectType == 31 {
		if len(specific) < 2 {
			return "", invalid
		}
		objectType = 32 + (int(specific[0]&0x07)<<3 | int(specific[1]>>5))
	}
	if objectType == 0 {
		return "", invalid
	}
	return "mp4a.40." + strconv.Itoa(objectType), nil
}

// sampleEntryCodecs is the RFC 6381 string of an AVC, HEVC or Dolby Vision entry; others get none (no I-frames).
func sampleEntryCodecs(kind string, children []byte) (string, error) {
	switch kind {
	case "avc1", "avc3":
		avcC, ok := mp4Child(children, "avcC")
		if !ok || len(avcC) < 4 {
			return "", errors.New("AVC entry has no avcC")
		}
		return fmt.Sprintf("%s.%02x%02x%02x", kind, avcC[1], avcC[2], avcC[3]), nil
	case "hvc1", "hev1":
		hvcC, ok := mp4Child(children, "hvcC")
		if !ok || len(hvcC) < 13 {
			return "", errors.New("HEVC entry has no hvcC")
		}
		var codecs strings.Builder
		codecs.WriteString(kind + ".")
		if space := hvcC[1] >> 6; space > 0 {
			codecs.WriteByte('A' + space - 1)
		}
		codecs.WriteString(strconv.Itoa(int(hvcC[1]&0x1f)) + ".")
		compatibility := binary.BigEndian.Uint32(hvcC[2:])
		var reversed uint32
		for bit := range 32 {
			reversed |= (compatibility >> bit & 1) << (31 - bit)
		}
		codecs.WriteString(strconv.FormatUint(uint64(reversed), 16) + ".")
		if hvcC[1]&0x20 != 0 {
			codecs.WriteByte('H')
		} else {
			codecs.WriteByte('L')
		}
		codecs.WriteString(strconv.Itoa(int(hvcC[12])))
		constraints := hvcC[6:12]
		last := -1
		for i, value := range constraints {
			if value != 0 {
				last = i
			}
		}
		for _, value := range constraints[:last+1] {
			codecs.WriteString(fmt.Sprintf(".%X", value))
		}
		return codecs.String(), nil
	case "dvh1", "dvhe":
		profile, level, _, ok := dolbyVisionConfig(children)
		if !ok {
			return "", errors.New("Dolby Vision entry has no dvcC")
		}
		return fmt.Sprintf("%s.%02d.%02d", kind, profile, level), nil
	}
	return "", fmt.Errorf("no I-frame playlist for %q video", kind)
}

// dolbyVisionConfig reads a dvcC or dvvC box: profile, level and base-layer compatibility id.
func dolbyVisionConfig(children []byte) (profile, level, compatibility int, ok bool) {
	box, found := mp4Child(children, "dvcC")
	if !found {
		box, found = mp4Child(children, "dvvC")
	}
	if !found || len(box) < 5 {
		return 0, 0, 0, false
	}
	return int(box[2] >> 1), int(box[2]&1)<<5 | int(box[3]>>3), int(box[4] >> 4), true
}

// videoRange is the HLS VIDEO-RANGE of an entry's colr nclx transfer, else PQ for Dolby Vision without a base layer.
func videoRange(kind string, children []byte) string {
	if colr, ok := mp4Child(children, "colr"); ok && len(colr) >= 10 && string(colr[:4]) == "nclx" {
		switch binary.BigEndian.Uint16(colr[6:]) {
		case 16:
			return "PQ"
		case 18:
			return "HLG"
		case 1, 6, 13, 14, 15:
			return "SDR"
		}
	}
	switch kind {
	case "dvh1", "dvhe", "dav1", "dva1":
		// Profile 5 and 10.0 are PQ even when FFmpeg writes no colr for their unspecified color.
		if profile, _, compatibility, ok := dolbyVisionConfig(children); ok && (profile == 5 || compatibility == 0) {
			return "PQ"
		}
	}
	return ""
}

// supplementalCodecs names the Dolby Vision layer of a backward-compatible HEVC entry (profile 8).
func supplementalCodecs(kind string, children []byte) string {
	if kind != "hvc1" && kind != "hev1" {
		return ""
	}
	profile, level, compatibility, ok := dolbyVisionConfig(children)
	brand := map[int]string{1: "db1p", 2: "db2g", 4: "db4h"}[compatibility]
	if !ok || profile != 8 || brand == "" {
		return ""
	}
	return fmt.Sprintf("dvh1.%02d.%02d/%s", profile, level, brand)
}

// parseIFrameSegment finds the byte range from a segment's first moof to the
// end of its first video sample, which must be a keyframe.
func parseIFrameSegment(path string, track iframeTrack) (iframeSpan, error) {
	var span iframeSpan
	file, err := os.Open(path)
	if err != nil {
		return span, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return span, err
	}
	size := info.Size()
	header := make([]byte, 16)
	for offset := int64(0); offset+8 <= size; {
		if _, err := file.ReadAt(header[:8], offset); err != nil {
			return span, err
		}
		boxSize, headerSize := int64(binary.BigEndian.Uint32(header)), int64(8)
		kind := string(header[4:8])
		switch boxSize {
		case 0:
			boxSize = size - offset
		case 1:
			if _, err := file.ReadAt(header[8:16], offset+8); err != nil {
				return span, err
			}
			large := binary.BigEndian.Uint64(header[8:16])
			if large > math.MaxInt64 {
				return span, errors.New("segment box is too large")
			}
			boxSize, headerSize = int64(large), 16
		}
		if boxSize < headerSize || boxSize > size-offset {
			return span, errors.New("segment box overruns the file")
		}
		if kind != "moof" {
			offset += boxSize
			continue
		}
		if boxSize > iframeMoofMaxBytes {
			return span, errors.New("segment moof is too large")
		}
		moof := make([]byte, boxSize-headerSize)
		if _, err := file.ReadAt(moof, offset+headerSize); err != nil {
			return span, err
		}
		start, length, err := leadingKeyframe(moof, offset, track)
		if err != nil {
			return span, err
		}
		end := start + length
		if start < offset+boxSize || end > size {
			return span, errors.New("keyframe lies outside the segment")
		}
		return iframeSpan{offset: offset, length: end - offset}, nil
	}
	return span, errors.New("segment has no moof")
}

// leadingKeyframe is the file offset and size of the first video sample in
// the moof at moofStart.
func leadingKeyframe(moof []byte, moofStart int64, track iframeTrack) (int64, int64, error) {
	trafs, err := mp4Children(moof)
	if err != nil {
		return 0, 0, err
	}
	firstTraf := true
	for _, traf := range trafs {
		if traf.kind != "traf" {
			continue
		}
		isFirst := firstTraf
		firstTraf = false
		tfhd, ok := mp4Child(traf.payload, "tfhd")
		if !ok || len(tfhd) < 8 || binary.BigEndian.Uint32(tfhd[4:]) != track.trackID {
			continue
		}
		flags := binary.BigEndian.Uint32(tfhd) & 0xffffff
		cursor := 8
		read32 := func(data []byte) (uint32, bool) {
			if len(data) < cursor+4 {
				return 0, false
			}
			value := binary.BigEndian.Uint32(data[cursor:])
			cursor += 4
			return value, true
		}
		base := moofStart
		switch {
		case flags&0x1 != 0:
			if len(tfhd) < cursor+8 {
				return 0, 0, errIFrameUnsupported
			}
			value := binary.BigEndian.Uint64(tfhd[cursor:])
			if value > math.MaxInt64 {
				return 0, 0, errIFrameUnsupported
			}
			base, cursor = int64(value), cursor+8
		case flags&0x020000 == 0 && !isFirst:
			return 0, 0, errIFrameUnsupported
		}
		sampleSize, sampleFlags, hasFlags := track.defaultSize, track.defaultFlags, track.hasDefaultFlags
		for _, field := range []uint32{0x2, 0x8, 0x10, 0x20} {
			if flags&field == 0 {
				continue
			}
			value, ok := read32(tfhd)
			if !ok {
				return 0, 0, errIFrameUnsupported
			}
			switch field {
			case 0x10:
				sampleSize = value
			case 0x20:
				sampleFlags, hasFlags = value, true
			}
		}
		trun, ok := mp4Child(traf.payload, "trun")
		if !ok || len(trun) < 8 || binary.BigEndian.Uint32(trun[4:]) == 0 {
			return 0, 0, errIFrameUnsupported
		}
		flags = binary.BigEndian.Uint32(trun) & 0xffffff
		cursor = 8
		if flags&0x1 == 0 {
			return 0, 0, errIFrameUnsupported
		}
		value, ok := read32(trun)
		if !ok {
			return 0, 0, errIFrameUnsupported
		}
		dataOffset := int64(int32(value))
		if flags&0x4 != 0 {
			if sampleFlags, ok = read32(trun); !ok {
				return 0, 0, errIFrameUnsupported
			}
			hasFlags = true
		}
		if flags&0x100 != 0 {
			if _, ok = read32(trun); !ok {
				return 0, 0, errIFrameUnsupported
			}
		}
		if flags&0x200 != 0 {
			if sampleSize, ok = read32(trun); !ok {
				return 0, 0, errIFrameUnsupported
			}
		}
		if flags&0x400 != 0 && flags&0x4 == 0 {
			if sampleFlags, ok = read32(trun); !ok {
				return 0, 0, errIFrameUnsupported
			}
			hasFlags = true
		}
		if !hasFlags || sampleFlags&sampleNonSync != 0 || sampleSize == 0 {
			return 0, 0, errIFrameUnsupported
		}
		return base + dataOffset, int64(sampleSize), nil
	}
	return 0, 0, errIFrameUnsupported
}
