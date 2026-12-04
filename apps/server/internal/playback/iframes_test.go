package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// ffmpegStage packages a short test pattern the way delivery does.
func ffmpegStage(t *testing.T, video ...string) string {
	t.Helper()
	return ffmpegPackage(t, video, []string{"-c:a", "aac"})
}

// ffmpegPackage packages a test pattern with the given encoders. A nil
// video or audio list leaves that track out.
func ffmpegPackage(t *testing.T, video, audio []string) string {
	t.Helper()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	root := t.TempDir()
	arguments := []string{"-hide_banner", "-loglevel", "error", "-nostdin", "-y",
		"-f", "lavfi", "-i", "testsrc2=size=320x180:rate=24", "-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000",
		"-t", "7"}
	if video != nil {
		arguments = append(arguments, "-map", "0:v:0")
		arguments = append(arguments, video...)
		arguments = append(arguments, "-force_key_frames", "expr:gte(t,n_forced*2)")
	}
	if audio != nil {
		arguments = append(arguments, "-map", "1:a:0", "-ac", "2")
		arguments = append(arguments, audio...)
	}
	arguments = append(arguments, "-f", "hls", "-hls_time", "2", "-hls_playlist_type", "event", "-hls_segment_type", "fmp4",
		"-hls_flags", "independent_segments+temp_file", "-hls_fmp4_init_filename", "init.mp4",
		"-hls_segment_filename", filepath.Join(root, "segment-%06d.m4s"), filepath.Join(root, "media.m3u8"))
	if output, err := exec.Command(ffmpeg, arguments...).CombinedOutput(); err != nil {
		t.Skipf("encoder unavailable: %v %s", err, output)
	}
	return root
}

func resourceOfKind(t *testing.T, resources []storage.CreatePlaybackResourceParams, kind string) (storage.CreatePlaybackResourceParams, bool) {
	t.Helper()
	for _, resource := range resources {
		if resource.Kind == kind {
			return resource, true
		}
	}
	return storage.CreatePlaybackResourceParams{}, false
}

func readResource(t *testing.T, root string, resource storage.CreatePlaybackResourceParams) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, resource.StorageKey))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

var byteRangeLine = regexp.MustCompile(`^#EXT-X-BYTERANGE:(\d+)@(\d+)$`)

func TestIFramePlaylistCoversEverySegmentKeyframe(t *testing.T) {
	for _, test := range []struct {
		name, codecs string
		video        []string
	}{
		{"h264", `CODECS="avc1.64`, []string{"-c:v", "libx264", "-pix_fmt", "yuv420p"}},
		{"hevc", `CODECS="hvc1.1.6.L`, []string{"-c:v", "libx265", "-tag:v", "hvc1", "-pix_fmt", "yuv420p",
			"-x265-params", "log-level=error"}},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := ffmpegStage(t, test.video...)
			resources, err := rewritePlaybackPackage(context.Background(), "session", root, 1_000_000)
			if err != nil {
				t.Fatal(err)
			}
			master, _ := resourceOfKind(t, resources, "master")
			iframe, ok := resourceOfKind(t, resources, "iframe_manifest")
			if !ok || iframe.ContentType != "application/vnd.apple.mpegurl" || iframe.SequenceNumber != 0 {
				t.Fatalf("no I-frame manifest resource: %+v", resources)
			}
			init, _ := resourceOfKind(t, resources, "init")
			masterBody := readResource(t, root, master)
			uri := `URI="/api/v1/playback-sessions/session/resources/` + iframe.ID + `"`
			var streamInf string
			for _, line := range strings.Split(masterBody, "\n") {
				if strings.HasPrefix(line, "#EXT-X-I-FRAME-STREAM-INF:") {
					streamInf = line
				}
			}
			if !strings.Contains(streamInf, "BANDWIDTH=") || !strings.Contains(streamInf, "AVERAGE-BANDWIDTH=") ||
				!strings.Contains(streamInf, test.codecs) || !strings.Contains(streamInf, "RESOLUTION=320x180") ||
				!strings.HasSuffix(streamInf, uri) {
				t.Fatalf("master I-frame stream is incomplete:\n%s", masterBody)
			}
			body := readResource(t, root, iframe)
			for _, tag := range []string{"#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-I-FRAMES-ONLY\n", "#EXT-X-TARGETDURATION:",
				"#EXT-X-MAP:URI=\"/api/v1/playback-sessions/session/resources/" + init.ID + "\"", "#EXT-X-ENDLIST"} {
				if !strings.Contains(body, tag) {
					t.Fatalf("I-frame playlist lacks %q:\n%s", tag, body)
				}
			}
			segments := map[string]storage.CreatePlaybackResourceParams{}
			for _, resource := range resources {
				if resource.Kind == "segment" {
					segments["/api/v1/playback-sessions/session/resources/"+resource.ID] = resource
				}
			}
			initBytes, err := os.ReadFile(filepath.Join(root, init.StorageKey))
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(body, "\n")
			ranges := 0
			for index, line := range lines {
				match := byteRangeLine.FindStringSubmatch(line)
				if match == nil {
					continue
				}
				ranges++
				segment, ok := segments[lines[index+1]]
				if !ok {
					t.Fatalf("byte range is not followed by a segment URI: %q", lines[index+1])
				}
				length, _ := strconv.ParseInt(match[1], 10, 64)
				offset, _ := strconv.ParseInt(match[2], 10, 64)
				data, err := os.ReadFile(filepath.Join(root, segment.StorageKey))
				if err != nil || offset+length > int64(len(data)) || length >= int64(len(data)) {
					t.Fatalf("range %d@%d does not fit a %d-byte segment", length, offset, len(data))
				}
				if string(data[offset+4:offset+8]) != "moof" {
					t.Fatalf("range does not start at a moof")
				}
				// The init plus the range alone must decode as a keyframe.
				probe := filepath.Join(t.TempDir(), "iframe.mp4")
				if err := os.WriteFile(probe, append(append([]byte{}, initBytes...), data[offset:offset+length]...), 0o600); err != nil {
					t.Fatal(err)
				}
				output, err := exec.Command("ffprobe", "-v", "error", "-select_streams", "v:0", "-show_entries",
					"frame=key_frame,pict_type", "-of", "csv=p=0", probe).Output()
				if err != nil || !strings.HasPrefix(strings.TrimSpace(string(output)), "1,I") {
					t.Fatalf("range does not decode to a keyframe: %v %q", err, output)
				}
			}
			if ranges != len(segments) || ranges < 3 {
				t.Fatalf("I-frame playlist lists %d of %d segments", ranges, len(segments))
			}
		})
	}
}

func TestIFramePlaylistOmittedWhenSegmentsCannotBeParsed(t *testing.T) {
	root := t.TempDir()
	for name, body := range map[string]string{
		"media.m3u8": "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-MAP:URI=\"init.mp4\"\n#EXTINF:2.000,\nsegment-000000.m4s\n#EXT-X-ENDLIST\n",
		"init.mp4":   "init", "segment-000000.m4s": "segment",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	resources, err := rewritePlaybackPackage(context.Background(), "session", root, 0)
	if err != nil {
		t.Fatalf("an unparsable segment failed packaging: %v", err)
	}
	if _, ok := resourceOfKind(t, resources, "iframe_manifest"); ok {
		t.Fatal("an unparsable package published an I-frame manifest")
	}
	master, _ := resourceOfKind(t, resources, "master")
	if body := readResource(t, root, master); strings.Contains(body, "I-FRAME") {
		t.Fatalf("master lists an I-frame playlist that was not published:\n%s", body)
	}
}

// AVFoundation loads an I-frame playlist's EXT-X-GAP entries anyway and fails
// on their 404, so an offset session, whose timeline starts with gaps, lists
// no I-frame playlist. Its media playlist keeps the gaps, which players skip.
func TestIFramePlaylistNeverListsOffsetGaps(t *testing.T) {
	root := ffmpegStage(t, "-c:v", "libx264", "-pix_fmt", "yuv420p")
	resources, err := rewritePlaybackSnapshot(context.Background(), "session", root, 1_000_000,
		map[string]namedPlaybackResource{}, map[string]string{}, newIFrameIndex(), 0, 4000)
	if err != nil {
		t.Fatal(err)
	}
	if iframe, ok := resourceOfKind(t, resources, "iframe_manifest"); ok {
		t.Fatalf("offset session lists an I-frame playlist:\n%s", readResource(t, root, iframe))
	}
	media, _ := resourceOfKind(t, resources, "media")
	if body := readResource(t, root, media); strings.Count(body, "#EXT-X-GAP") != 2 {
		t.Fatalf("offset media playlist lost its gaps:\n%s", body)
	}
	master, _ := resourceOfKind(t, resources, "master")
	if body := readResource(t, root, master); !strings.Contains(body,
		`CODECS="avc1.64000c,mp4a.40.2",RESOLUTION=320x180`+"\n") || strings.Contains(body, "I-FRAME") {
		t.Fatalf("offset master stream lacks its codecs or lists I-frames:\n%s", body)
	}
}

// A gap ends the I-frame list: what comes before it stays, without ENDLIST,
// and nothing after it is listed.
func TestIFramePlaylistStopsAtTheFirstGap(t *testing.T) {
	root := ffmpegStage(t, "-c:v", "libx264", "-pix_fmt", "yuv420p")
	lines := []string{"#EXTM3U", "#EXT-X-TARGETDURATION:2", "#EXT-X-PLAYLIST-TYPE:VOD", `#EXT-X-MAP:URI="i"`,
		"#EXTINF:2.000,", "s0", "#EXTINF:2.000,", "#EXT-X-GAP", gapSegmentURI("session"), "#EXTINF:2.000,", "s1",
		"#EXT-X-ENDLIST"}
	variant, err := buildIFramePlaylist(root, lines, map[int]string{3: "init.mp4"},
		map[int]string{5: "segment-000000.m4s", 10: "segment-000001.m4s"}, nil)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(variant.body, "#EXT-X-BYTERANGE") != 1 || strings.Count(variant.body, "#EXTINF") != 1 ||
		strings.Contains(variant.body, "GAP") || strings.Contains(variant.body, "/gap") ||
		strings.Contains(variant.body, "ENDLIST") || strings.Contains(variant.body, "PLAYLIST-TYPE:VOD") {
		t.Fatalf("I-frame playlist past a gap:\n%s", variant.body)
	}
}

func TestIFrameIndexParsesEachSegmentOnce(t *testing.T) {
	root := ffmpegStage(t, "-c:v", "libx264", "-pix_fmt", "yuv420p")
	index := newIFrameIndex()
	lines := []string{"#EXTM3U", "#EXT-X-MAP:URI=\"init\"", "#EXTINF:2.000,", "segment"}
	build := func() error {
		_, err := buildIFramePlaylist(root, lines, map[int]string{1: "init.mp4"}, map[int]string{3: "segment-000000.m4s"}, index)
		return err
	}
	if err := build(); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(root, "segment-000000.m4s")); err != nil {
		t.Fatal(err)
	}
	if err := build(); err != nil {
		t.Fatalf("a cached segment was read again: %v", err)
	}
}

func TestHEVCCodecString(t *testing.T) {
	hvcC := make([]byte, 23)
	hvcC[1] = 0x01                                   // Main, main tier
	binary.BigEndian.PutUint32(hvcC[2:], 0x60000000) // compatible with Main and Main 10
	hvcC[6], hvcC[12] = 0xb0, 93                     // progressive, non-packed, frame-only; level 3.1
	box := append(binary.BigEndian.AppendUint32(nil, 8+uint32(len(hvcC))), "hvcC"...)
	codecs, err := sampleEntryCodecs("hvc1", append(box, hvcC...))
	if err != nil || codecs != "hvc1.1.6.L93.B0" {
		t.Fatalf("HEVC codec string = %q, %v", codecs, err)
	}
	hvcC[1] = 0x22 // Main 10, high tier
	binary.BigEndian.PutUint32(hvcC[2:], 0x20000000)
	hvcC[6], hvcC[12] = 0x90, 150
	codecs, _ = sampleEntryCodecs("hev1", append(box, hvcC...))
	if codecs != "hev1.2.4.H150.90" {
		t.Fatalf("HEVC Main 10 codec string = %q", codecs)
	}
	if _, err := sampleEntryCodecs("dvh1", nil); err == nil {
		t.Fatal("Dolby Vision entry got an I-frame playlist")
	}
}

func mp4TestBox(kind string, payload ...[]byte) []byte {
	size := 8
	for _, part := range payload {
		size += len(part)
	}
	box := append(binary.BigEndian.AppendUint32(nil, uint32(size)), kind...)
	for _, part := range payload {
		box = append(box, part...)
	}
	return box
}

func TestLeadingKeyframeRejectsNonSyncSample(t *testing.T) {
	be := func(values ...uint32) []byte {
		out := []byte{}
		for _, value := range values {
			out = binary.BigEndian.AppendUint32(out, value)
		}
		return out
	}
	track := iframeTrack{trackID: 1}
	moof := func(firstFlags uint32) []byte {
		tfhd := mp4TestBox("tfhd", be(0x020000, 1))
		// data offset, first sample flags, one sample size
		trun := mp4TestBox("trun", be(0x000205, 1, 200, firstFlags, 1000))
		return mp4TestBox("traf", tfhd, trun)
	}
	start, length, err := leadingKeyframe(moof(0x02000000), 64, track)
	if err != nil || start != 264 || length != 1000 {
		t.Fatalf("keyframe = %d+%d, %v", start, length, err)
	}
	if _, _, err := leadingKeyframe(moof(0x01010000), 64, track); !errors.Is(err, errIFrameUnsupported) {
		t.Fatalf("a non-sync first sample was listed: %v", err)
	}
	if _, _, err := leadingKeyframe(moof(0), 64, iframeTrack{trackID: 2}); !errors.Is(err, errIFrameUnsupported) {
		t.Fatalf("a moof without the video track was listed: %v", err)
	}
}

var (
	h264Video = []string{"-c:v", "libx264", "-pix_fmt", "yuv420p"}
	hevcVideo = []string{"-c:v", "libx265", "-tag:v", "hvc1", "-pix_fmt", "yuv420p", "-x265-params", "log-level=error"}
	aacAudio  = []string{"-c:a", "aac"}
)

// expectMaster checks a package's master text exactly. Each %d in want
// stands for the I-frame bandwidths, which follow the encode.
func expectMaster(t *testing.T, root string, resources []storage.CreatePlaybackResourceParams, want string) {
	t.Helper()
	master, _ := resourceOfKind(t, resources, "master")
	media, _ := resourceOfKind(t, resources, "media")
	iframe, _ := resourceOfKind(t, resources, "iframe_manifest")
	want = strings.NewReplacer("{media}", media.ID, "{iframe}", iframe.ID).Replace(want)
	pattern := "^" + strings.ReplaceAll(regexp.QuoteMeta(want), "%d", `[1-9][0-9]*`) + "$"
	if body := readResource(t, root, master); !regexp.MustCompile(pattern).MatchString(body) {
		t.Fatalf("master:\n%s\nwant:\n%s", body, want)
	}
}

func TestMasterStreamListsEveryCodec(t *testing.T) {
	const prefix = "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,"
	const media = "/api/v1/playback-sessions/session/resources/{media}\n"
	const iframe = "#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d,"
	const iframeURI = `URI="/api/v1/playback-sessions/session/resources/{iframe}"` + "\n"
	for _, test := range []struct {
		name         string
		video, audio []string
		want         string
		contains     string
	}{
		{"h264 aac", h264Video, aacAudio, prefix + `CODECS="avc1.64000c,mp4a.40.2",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"hevc aac", hevcVideo, aacAudio, prefix + `CODECS="hvc1.1.6.L60.90,mp4a.40.2",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="hvc1.1.6.L60.90",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 ac-3", h264Video, []string{"-c:a", "ac3"}, prefix + `CODECS="avc1.64000c,ac-3",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 e-ac-3", h264Video, []string{"-c:a", "eac3"}, prefix + `CODECS="avc1.64000c,ec-3",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 opus", h264Video, []string{"-c:a", "libopus"}, prefix + `CODECS="avc1.64000c,Opus",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 flac", h264Video, []string{"-c:a", "flac"}, prefix + `CODECS="avc1.64000c,fLaC",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 alac", h264Video, []string{"-c:a", "alac"}, prefix + `CODECS="avc1.64000c,alac",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"h264 only", h264Video, nil, prefix + `CODECS="avc1.64000c",RESOLUTION=320x180` + "\n" + media +
			iframe + `CODECS="avc1.64000c",RESOLUTION=320x180,` + iframeURI, ""},
		{"aac only", nil, aacAudio, prefix + `CODECS="mp4a.40.2"` + "\n" + media, ""},
		{"hevc pq", []string{"-c:v", "libx265", "-tag:v", "hvc1", "-pix_fmt", "yuv420p10le",
			"-vf", "setparams=color_primaries=bt2020:color_trc=smpte2084:colorspace=bt2020nc", "-x265-params", "log-level=error"}, aacAudio, "", ",VIDEO-RANGE=PQ"},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := ffmpegPackage(t, test.video, test.audio)
			resources, err := rewritePlaybackPackage(context.Background(), "session", root, 1_000_000)
			if err != nil {
				t.Fatal(err)
			}
			if test.want == "" {
				master, _ := resourceOfKind(t, resources, "master")
				body := readResource(t, root, master)
				// Both the stream and the I-frame line state it.
				if strings.Count(body, test.contains) != 2 || !strings.Contains(body, "#EXT-X-I-FRAME-STREAM-INF:") {
					t.Fatalf("master lacks %q on each line:\n%s", test.contains, body)
				}
				return
			}
			expectMaster(t, root, resources, test.want)
		})
	}
}

// An entry the parser does not know leaves the master as before I-frames:
// no codecs, no resolution and no I-frame playlist.
func TestMasterWithoutCompleteCodecsListsNoIFrames(t *testing.T) {
	const want = "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-STREAM-INF:BANDWIDTH=%d,AVERAGE-BANDWIDTH=%d\n" +
		"/api/v1/playback-sessions/session/resources/{media}\n"
	for _, entry := range []string{"mp4a", "avc1"} {
		t.Run(entry, func(t *testing.T) {
			root := ffmpegPackage(t, h264Video, aacAudio)
			path := filepath.Join(root, "init.mp4")
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			stsd := bytes.Index(data, []byte("stsd"))
			at := bytes.Index(data[stsd:], []byte(entry))
			if stsd < 0 || at < 0 {
				t.Fatalf("init has no %s entry", entry)
			}
			copy(data[stsd+at:], "zzzz")
			if err := os.WriteFile(path, data, 0o600); err != nil {
				t.Fatal(err)
			}
			resources, err := rewritePlaybackPackage(context.Background(), "session", root, 1_000_000)
			if err != nil {
				t.Fatal(err)
			}
			if _, ok := resourceOfKind(t, resources, "iframe_manifest"); ok {
				t.Fatal("a package with an unknown entry published an I-frame manifest")
			}
			expectMaster(t, root, resources, want)
		})
	}
}

func TestAACCodecString(t *testing.T) {
	for _, test := range []struct {
		name   string
		config []byte
		want   string
	}{
		{"LC", []byte{0x12, 0x10}, "mp4a.40.2"},
		{"HE", []byte{0x2b, 0x92, 0x08, 0x00}, "mp4a.40.5"},
		{"escape", []byte{0xf8, 0x40}, "mp4a.40.34"},
	} {
		specific := append([]byte{0x05, byte(len(test.config))}, test.config...)
		config := append(append([]byte{0x04, byte(13 + len(specific)), 0x40, 0x15}, make([]byte, 11)...), specific...)
		es := append([]byte{0x03, 0x80, 0x80, 0x80, byte(3 + len(config)), 0, 1, 0}, config...)
		if codecs, err := aacCodecs(es); err != nil || codecs != test.want {
			t.Errorf("%s: AAC codec string = %q, %v", test.name, codecs, err)
		}
	}
	mp3 := []byte{0x03, 18, 0, 1, 0, 0x04, 13, 0x6b, 0x15}
	if _, err := aacCodecs(append(mp3, make([]byte, 11)...)); err == nil {
		t.Error("MP3 got an AAC codec string")
	}
}

func dvcCBox(profile, level, compatibility int) []byte {
	payload := []byte{1, 0, byte(profile<<1 | level>>5), byte((level&0x1f)<<3 | 0x5), byte(compatibility << 4)}
	return mp4TestBox("dvcC", append(payload, make([]byte, 19)...))
}

func colrBox(transfer uint16) []byte {
	payload := []byte("nclx")
	payload = binary.BigEndian.AppendUint16(payload, 9)
	payload = binary.BigEndian.AppendUint16(payload, transfer)
	payload = binary.BigEndian.AppendUint16(payload, 9)
	return mp4TestBox("colr", append(payload, 0))
}

func TestDolbyVisionSampleEntries(t *testing.T) {
	if profile, level, compatibility, ok := dolbyVisionConfig(dvcCBox(8, 6, 1)); !ok || profile != 8 || level != 6 || compatibility != 1 {
		t.Fatalf("dvcC read as %d.%d/%d ok=%t", profile, level, compatibility, ok)
	}
	if codecs, err := sampleEntryCodecs("dvh1", dvcCBox(5, 9, 0)); err != nil || codecs != "dvh1.05.09" {
		t.Fatalf("profile 5 codecs %q err=%v", codecs, err)
	}
	for transfer, want := range map[uint16]string{16: "PQ", 18: "HLG", 1: "SDR", 6: "SDR", 13: "SDR", 2: "", 4: ""} {
		if got := videoRange("hvc1", colrBox(transfer)); got != want {
			t.Errorf("transfer %d: %q, want %q", transfer, got, want)
		}
	}
	if got := videoRange("hvc1", nil); got != "" {
		t.Errorf("no colr: %q", got)
	}
	if got := videoRange("dvh1", dvcCBox(5, 9, 0)); got != "PQ" {
		t.Errorf("profile 5 without colr: %q", got)
	}
	if got := videoRange("dav1", dvcCBox(10, 9, 0)); got != "PQ" {
		t.Errorf("profile 10.0 without colr: %q", got)
	}
	if got := videoRange("hvc1", dvcCBox(5, 9, 0)); got != "" {
		t.Errorf("hvc1 without colr: %q", got)
	}
	if got := videoRange("dvh1", append(dvcCBox(5, 9, 0), colrBox(1)...)); got != "SDR" {
		t.Errorf("profile 5 with an SDR colr: %q", got)
	}
	if got := supplementalCodecs("hvc1", dvcCBox(8, 6, 1)); got != "dvh1.08.06/db1p" {
		t.Errorf("8.1 supplemental %q", got)
	}
	if got := supplementalCodecs("hvc1", dvcCBox(8, 6, 4)); got != "dvh1.08.06/db4h" {
		t.Errorf("8.4 supplemental %q", got)
	}
}

func TestIFrameStreamInfStatesRange(t *testing.T) {
	line := iframeStreamInf(iframeVariant{peak: 10, average: 8, codecs: "dvh1.05.09", videoRange: "PQ", width: 8, height: 4}, "u")
	want := `#EXT-X-I-FRAME-STREAM-INF:BANDWIDTH=10,AVERAGE-BANDWIDTH=8,CODECS="dvh1.05.09",RESOLUTION=8x4,VIDEO-RANGE=PQ,URI="u"` + "\n"
	if line != want {
		t.Fatalf("%q\nwant %q", line, want)
	}
	variant := iframeVariant{codecs: "hvc1.2.4.L90", videoRange: "PQ", width: 8, height: 4}
	if !iframeFits(variant, "hvc1.2.4.L90,mp4a.40.2", 8, 4, "PQ") || iframeFits(variant, "hvc1.2.4.L90,mp4a.40.2", 8, 4, "") {
		t.Fatal("I-frame range must match the stream line's")
	}
}

func TestStreamInfStatesRangeAndDolbyVision(t *testing.T) {
	line := streamInf(10, 8, streamAttrs{codecs: "hvc1.2.4.L150.90,mp4a.40.2", width: 3840, height: 2160,
		videoRange: "PQ", supplemental: "dvh1.08.06/db1p"}, false)
	want := `#EXT-X-STREAM-INF:BANDWIDTH=10,AVERAGE-BANDWIDTH=8,CODECS="hvc1.2.4.L150.90,mp4a.40.2",` +
		`SUPPLEMENTAL-CODECS="dvh1.08.06/db1p",RESOLUTION=3840x2160,VIDEO-RANGE=PQ` + "\n"
	if line != want {
		t.Fatalf("%q\nwant %q", line, want)
	}
}

// An entry sampleEntryCodecs rejects (AV1) still states its range.
func TestRangeWithoutCodecs(t *testing.T) {
	entry := append(make([]byte, 78), colrBox(16)...)
	trak := mp4TestBox("tkhd", make([]byte, 84))
	info, err := parseVideoTrack(trak, mp4Box{kind: "av01", payload: entry})
	if err == nil || info.videoRange != "PQ" || info.codecs != "" {
		t.Fatalf("av01 track range %q codecs %q err=%v", info.videoRange, info.codecs, err)
	}
	line := streamInf(10, 8, streamAttrs{videoRange: "PQ"}, false)
	if want := "#EXT-X-STREAM-INF:BANDWIDTH=10,AVERAGE-BANDWIDTH=8,VIDEO-RANGE=PQ\n"; line != want {
		t.Fatalf("%q, want %q", line, want)
	}
}

func TestStreamAttributesAgreeOnRange(t *testing.T) {
	index := newIFrameIndex()
	index.inits["a"] = initInfo{codecs: "hvc1.2.4.L90", videoRange: "PQ", width: 8, height: 4}
	index.inits["b"] = initInfo{codecs: "hvc1.2.4.L90", videoRange: "HLG", width: 8, height: 4}
	index.inits["c"] = initInfo{codecs: "hvc1.2.4.L90", videoRange: "PQ", width: 8, height: 4}
	if got := streamAttributes("", map[int]string{0: "a", 1: "b"}, index); got.codecs == "" || got.videoRange != "" {
		t.Fatalf("disagreeing ranges: %+v", got)
	}
	if got := streamAttributes("", map[int]string{0: "a", 1: "c"}, index); got.videoRange != "PQ" || got.codecs == "" {
		t.Fatalf("agreeing ranges: %+v", got)
	}
}
