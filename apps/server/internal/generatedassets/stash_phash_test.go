package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/color"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/disintegration/imaging"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// stashV0320FrameTimes is Stash v0.32.0's frame-time arithmetic, copied from
// pkg/hash/videophash/phash.go generateSprite for the test to compare with.
func stashV0320FrameTimes(duration float64) []float64 {
	chunkCount := 5 * 5
	offset := 0.05 * duration
	stepSize := (0.9 * duration) / float64(chunkCount)
	var times []float64
	for i := 0; i < chunkCount; i++ {
		time := offset + (float64(i) * stepSize)
		times = append(times, time)
	}
	return times
}

func TestStashFileDurationRoundsFormatDurationLikeStash(t *testing.T) {
	for _, item := range []struct {
		probe string
		want  float64
	}{
		{"921.483000", 921.48}, {"1834.067000", 1834.07}, {"10.000000", 10}, {"0.400000", 0.4},
		{"5.005000", math.Round(5.005*100) / 100}, {"", 0}, {"N/A", 0},
	} {
		if got := stashFileDuration(item.probe); got != item.want {
			t.Errorf("duration %q = %v, want %v", item.probe, got, item.want)
		}
	}
}

func TestStashPHashFrameTimesUseStashFormulaAndOrder(t *testing.T) {
	for _, probe := range []string{"921.483000", "1834.067000", "10.000000", "0.400000", "24.023220", "3599.999000"} {
		duration := stashFileDuration(probe)
		got, want := stashPHashFrameTimes(duration), stashV0320FrameTimes(duration)
		if len(got) != stashPHashFrameCount {
			t.Fatalf("%s: %d frame times", probe, len(got))
		}
		for index := range got {
			if math.Float64bits(got[index]) != math.Float64bits(want[index]) ||
				fmt.Sprint(got[index]) != fmt.Sprint(want[index]) {
				t.Errorf("%s frame %d: %v, Stash %v", probe, index, got[index], want[index])
			}
		}
	}
	// The superseded recipe scaled a millisecond duration after summing the
	// fractions; it put frame 15 of one test file one frame off. The exact
	// order gives different times for a duration like 921.483 s.
	duration := stashFileDuration("921.483000")
	old := (0.05 + 15*(0.9/stashPHashFrameCount)) * (921_483.0 / 1000)
	if got := stashPHashFrameTimes(duration)[15]; got == old {
		t.Fatalf("frame 15 at %v still uses the superseded duration and order", got)
	}
	if got := fmt.Sprint(stashPHashFrameTimes(10)[0]); got != "0.5" {
		t.Fatalf("frame 0 of 10 s seeks to %s, want 0.5", got)
	}
}

func TestStashPHashFrameArgsAreStashScreenshotTime(t *testing.T) {
	software := ffmpegGenerator{path: "ffmpeg"}
	seconds := stashPHashFrameTimes(stashFileDuration("921.483000"))[15]
	seek := fmt.Sprint(seconds)
	for _, item := range []struct {
		name     string
		slowSeek bool
		threads  int
		want     []string
	}{
		{"fast seek, FFmpeg's default threads", false, 0, []string{"-v", "error", "-y", "-ss", seek, "-i", "in.mp4",
			"-frames:v", "1", "-vf", "scale=160:-2", "-c:v", "bmp", "-f", "rawvideo", "-"}},
		{"accurate seek", true, 0, []string{"-v", "error", "-y", "-i", "in.mp4", "-ss", seek,
			"-frames:v", "1", "-vf", "scale=160:-2", "-c:v", "bmp", "-f", "rawvideo", "-"}},
		{"thread-variance check", false, 1, []string{"-v", "error", "-y", "-threads", "1", "-ss", seek, "-i", "in.mp4",
			"-frames:v", "1", "-vf", "scale=160:-2", "-c:v", "bmp", "-f", "rawvideo", "-"}},
	} {
		if got := stashPHashFrameArgs(software, "in.mp4", seconds, item.slowSeek, item.threads); !slices.Equal(got, item.want) {
			t.Errorf("%s:\n got %q\nwant %q", item.name, got, item.want)
		}
	}
}

func TestStashPHashSourceProbe(t *testing.T) {
	// Stash's getStreamIndex skips attached pictures and prefers the default
	// video stream, else the first.
	source, err := parseStashPHashSource([]byte(`{"programs":[],"streams":[
		{"codec_type":"video","codec_name":"mjpeg","width":600,"height":600,"disposition":{"default":1,"attached_pic":1}},
		{"codec_type":"audio","codec_name":"aac","disposition":{"default":1}},
		{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"disposition":{"default":0}},
		{"codec_type":"video","codec_name":"hevc","profile":"Main","width":5760,"height":2880,"pix_fmt":"yuv420p",
			"disposition":{"default":1}}],"format":{"duration":"921.483000"}}`))
	if err != nil || source.duration != 921.48 || source.layout != (videoLayout{codec: "hevc", pixelFormat: "yuv420p",
		profile: "Main", width: 5760, height: 2880}) {
		t.Fatalf("source = %#v, %v", source, err)
	}
	source, err = parseStashPHashSource([]byte(`{"streams":[
		{"codec_type":"video","codec_name":"h264","width":1920,"height":1080,"disposition":{"default":0}},
		{"codec_type":"video","codec_name":"hevc","width":3840,"height":2160,"disposition":{"default":0}}],
		"format":{"duration":"10.000000"}}`))
	if err != nil || source.layout.codec != "h264" {
		t.Fatalf("without a default stream Stash takes the first video stream: %#v, %v", source, err)
	}
	source, err = parseStashPHashSource([]byte(`{"streams":[],"format":{}}`))
	if err != nil || source.duration != 0 {
		t.Fatalf("a source without a format duration = %#v, %v; Stash samples it at zero", source, err)
	}
	if _, err := parseStashPHashSource([]byte(`{"error":{"code":-13,"string":"Permission denied"}}`)); errors.Is(err, errStashProbeRejected) {
		t.Fatalf("an FFprobe permission error = %v, want an access failure, not a rejection", err)
	}
	if _, err := parseStashPHashSource([]byte(`{"error":{"code":-1094995529,"string":"Invalid data found when processing input"}}`)); !errors.Is(err, errStashProbeRejected) {
		t.Fatalf("an FFprobe error = %v, want the source rejected as Stash rejects it", err)
	}
}

func TestStashProbeArgsAreStashNewVideoFile(t *testing.T) {
	if got, want := stashProbeArgs(8, "in.mp4"), []string{"-v", "quiet", "-print_format", "json", "-show_format",
		"-show_streams", "-show_error", "-show_entries", "stream_side_data=rotation", "in.mp4"}; !slices.Equal(got, want) {
		t.Fatalf("FFprobe 8 arguments = %q, want %q", got, want)
	}
	if got, want := stashProbeArgs(4, "in.mp4"), []string{"-v", "quiet", "-print_format", "json", "-show_format",
		"-show_streams", "-show_error", "in.mp4"}; !slices.Equal(got, want) {
		t.Fatalf("FFprobe 4 arguments = %q, want %q", got, want)
	}
}

func TestParseCPUCapacityKeepsFractionalQuotas(t *testing.T) {
	for fields, want := range map[string]float64{"800000 100000": 8, "150000 100000": 1.5, "max 100000": 0, "": 0} {
		got, ok := parseCPUCapacity(strings.Fields(fields))
		if got != want || ok != (want > 0) {
			t.Errorf("CPU quota %q = %g/%t, want %g", fields, got, ok, want)
		}
	}
}

func TestThreadVarianceCheckCoversVRResolutions(t *testing.T) {
	for _, item := range []struct {
		width, height int
		checked       bool
	}{
		{1920, 1080, false}, {2560, 1440, false}, {3840, 2160, true}, {3840, 1920, true}, {5760, 2880, true},
		{8192, 4096, true}, {2048, 2048, true}, {1920, 3840, true}, {1440, 1920, true}, {3839, 1919, false},
	} {
		if got := threadVarianceChecked(videoLayout{width: item.width, height: item.height}); got != item.checked {
			t.Errorf("%dx%d checked = %t, want %t", item.width, item.height, got, item.checked)
		}
	}
}

// TestStashPHashFrameHeightIsEven proves scale=160:-2 on real FFmpeg: sources
// whose 160 px wide frame would have an odd height get Stash's even height.
func TestStashPHashFrameHeightIsEven(t *testing.T) {
	ffmpeg := requireTool(t, "VELVET_FFMPEG_PATH", "ffmpeg")
	root := t.TempDir()
	for _, item := range []struct {
		name   string
		filter string
		height int
	}{
		{"1920x1088.mkv", "testsrc2=size=1920x1088:rate=10,format=yuv420p", 90},
		{"317x177.mkv", "testsrc2=size=320x180:rate=10,format=yuv444p,crop=317:177:1:1", 90},
	} {
		input := filepath.Join(root, item.name)
		create := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", item.filter, "-t", "2",
			"-c:v", "ffv1", "-y", input)
		if output, err := create.CombinedOutput(); err != nil {
			t.Fatalf("create %s: %v: %s", item.name, err, output)
		}
		frame, err := (ffmpegGenerator{path: ffmpeg}).grabStashPHashFrame(context.Background(), input, 1, false, 0)
		if err != nil {
			t.Fatalf("grab %s: %v", item.name, err)
		}
		if size := frame.image.Bounds().Size(); size.X != stashPHashWidth || size.Y != item.height {
			t.Fatalf("%s frame is %dx%d, want 160x%d", item.name, size.X, size.Y, item.height)
		}
	}
}

func requireTool(t *testing.T, env, name string) string {
	t.Helper()
	candidate := strings.TrimSpace(os.Getenv(env))
	if candidate == "" {
		candidate = name
	}
	path, err := exec.LookPath(candidate)
	if err != nil {
		t.Fatalf("this test requires %s (set %s or put it on PATH): %v", name, env, err)
	}
	return path
}

// fakeFrameFFmpeg writes an FFmpeg stand-in that logs each invocation and
// writes a 160x90 BMP. rules run in order on the arguments; the first that
// matches decides the outcome.
func fakeFrameFFmpeg(t *testing.T, rules string) (string, string) {
	t.Helper()
	directory := t.TempDir()
	for name, shade := range map[string]uint8{"frame.bmp": 0, "other.bmp": 200} {
		file, err := os.Create(filepath.Join(directory, name))
		if err != nil {
			t.Fatal(err)
		}
		picture := image.NewGray(image.Rect(0, 0, stashPHashWidth, 90))
		picture.SetGray(3, 3, color.Gray{Y: shade})
		if err := imaging.Encode(file, picture, imaging.BMP); err != nil {
			t.Fatal(err)
		}
		_ = file.Close()
	}
	log := filepath.Join(directory, "calls.log")
	script := "#!/bin/sh\nseek=\nfast=\nthreads=\nprevious=\nseen_input=\n" +
		"for argument do\n" +
		"  if [ \"$previous\" = -ss ]; then seek=$argument; if [ -z \"$seen_input\" ]; then fast=1; fi; fi\n" +
		"  if [ \"$previous\" = -threads ]; then threads=$argument; fi\n" +
		"  if [ \"$argument\" = -i ]; then seen_input=1; fi\n" +
		"  previous=$argument\n" +
		"done\n" +
		"echo \"$seek fast=$fast threads=$threads\" >> " + log + "\n" +
		rules +
		"cat " + filepath.Join(directory, "frame.bmp") + "\n"
	path := filepath.Join(directory, "ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, log
}

// fakeCalls is every invocation a fake logged, one per line. A fake killed
// before it reached its logging line (a stall timer can do that on a loaded
// machine) logged nothing, so a log that was never written means no logged
// calls, and a test proves a killed grab ran from what the product reports.
func fakeCalls(t *testing.T, log string) []string {
	t.Helper()
	payload, err := os.ReadFile(log)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSpace(string(payload)), "\n")
}

func TestStashPHashFramesRetryWithAccurateSeekLikeStash(t *testing.T) {
	times := stashPHashFrameTimes(10)
	failing := fmt.Sprint(times[6])
	// Frame 6 fails with a fast seek only; Stash then grabs it and every later
	// frame with an accurate seek.
	ffmpeg, log := fakeFrameFFmpeg(t, "if [ \"$seek\" = "+failing+" ] && [ -n \"$fast\" ]; then echo boom >&2; exit 1; fi\n")
	frames, err := (ffmpegGenerator{path: ffmpeg}).stashPHashFrames(context.Background(), "scene.mp4", times)
	if err != nil || len(frames) != stashPHashFrameCount {
		t.Fatalf("frames = %d, %v", len(frames), err)
	}
	for index, frame := range frames {
		if frame.image == nil || frame.slowSeek != (index >= 6) {
			t.Fatalf("frame %d slow seek = %t, want %t", index, frame.slowSeek, index >= 6)
		}
	}
	calls := fakeCalls(t, log)
	for index, seconds := range times {
		seek := fmt.Sprint(seconds)
		fast := slices.Contains(calls, seek+" fast=1 threads=")
		slow := slices.Contains(calls, seek+" fast= threads=")
		// Frames up to the failing one are grabbed fast; later fast grabs may
		// be stopped, as their results could not count.
		if (index <= 6 && !fast) || slow != (index >= 6) {
			t.Fatalf("frame %d at %s: fast %t, accurate %t; calls %q", index, seek, fast, slow, calls)
		}
	}

	// A frame that fails with an accurate seek too fails the pHash, naming it.
	ffmpeg, _ = fakeFrameFFmpeg(t, "if [ \"$seek\" = "+failing+" ]; then echo boom >&2; exit 1; fi\n")
	_, err = (ffmpegGenerator{path: ffmpeg}).stashPHashFrames(context.Background(), "scene.mp4", times)
	if err == nil || !strings.Contains(err.Error(), "frame 6:") || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("error = %v, want frame 6's own failure", err)
	}
}

func TestStashPHashFramesStopAtDamagedSource(t *testing.T) {
	times := stashPHashFrameTimes(10)
	damaged := fmt.Sprint(times[6])
	// FFmpeg still writes a concealed frame and exits zero for a damaged one.
	ffmpeg, _ := fakeFrameFFmpeg(t, "if [ \"$seek\" = "+damaged+
		" ]; then echo '[hevc @ 0x1] Invalid NAL unit size (0 > 19704).' >&2; fi\n")
	_, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(context.Background(), "scene.mp4",
		stashPHashSource{duration: 10})
	if !errors.Is(err, errMediaDamaged) || !strings.Contains(err.Error(), "Invalid NAL unit size") ||
		!strings.Contains(err.Error(), "within the GOP decoded for the sample at "+fmt.Sprintf("%.3f", times[6])+"s") {
		t.Fatalf("error = %v, want the source reported damaged within the sample's GOP", err)
	}
	if code, retryable := classifyGenerationFailure(err); code != "media_damaged" || retryable {
		t.Fatalf("damaged source failure = %s/%v, want a terminal media_damaged", code, retryable)
	}
}

func TestThreadVarianceMarksVRSourceDamaged(t *testing.T) {
	times := stashPHashFrameTimes(10)
	vr := stashPHashSource{duration: 10, layout: videoLayout{codec: "hevc", width: 5760, height: 2880}}
	// Intact: one thread decodes the same pixels, so the pHash is stored.
	ffmpeg, log := fakeFrameFFmpeg(t, "")
	if _, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(context.Background(), "scene.mp4", vr); err != nil {
		t.Fatalf("intact VR source: %v", err)
	}
	calls := fakeCalls(t, log)
	for _, seconds := range times {
		if !slices.Contains(calls, fmt.Sprint(seconds)+" fast=1 threads=1") {
			t.Fatalf("the sample at %v was not decoded with one thread: %q", seconds, calls)
		}
	}
	// Below VR resolution the check does not run.
	ffmpeg, log = fakeFrameFFmpeg(t, "")
	flat := stashPHashSource{duration: 10, layout: videoLayout{codec: "h264", width: 1920, height: 1080}}
	if _, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(context.Background(), "scene.mp4", flat); err != nil {
		t.Fatalf("flat source: %v", err)
	}
	if calls := fakeCalls(t, log); len(calls) != stashPHashFrameCount || slices.ContainsFunc(calls, func(call string) bool {
		return strings.HasSuffix(call, "threads=1")
	}) {
		t.Fatalf("flat source calls = %q, want the 25 Stash grabs only", calls)
	}
	// Damaged: frame 14 decodes differently with one thread.
	varying := fmt.Sprint(times[14])
	ffmpeg, _ = fakeFrameFFmpeg(t, "if [ \"$seek\" = "+varying+" ] && [ \"$threads\" = 1 ]; then cat "+
		"\"$(dirname \"$0\")/other.bmp\"; exit 0; fi\n")
	_, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(context.Background(), "scene.mp4", vr)
	if !errors.Is(err, errMediaDamaged) || !strings.Contains(err.Error(), "differs between one and the default") ||
		!strings.Contains(err.Error(), fmt.Sprintf("%.3f", times[14])) {
		t.Fatalf("error = %v, want the thread-dependent source reported damaged", err)
	}
	if code, retryable := classifyGenerationFailure(err); code != "media_damaged" || retryable {
		t.Fatalf("thread-dependent source failure = %s/%v, want a terminal media_damaged", code, retryable)
	}
}

// TestStashPHashFramesIgnoreDamageStashWouldNotDecode puts a retryable
// fast-seek failure at frame 3 and a damage report on frame 10's fast seek
// only. Stash switches to accurate seeks at frame 3, so it never decodes
// frame 10 with a fast seek; the pHash must not fail on that report.
func TestStashPHashFramesIgnoreDamageStashWouldNotDecode(t *testing.T) {
	times := stashPHashFrameTimes(10)
	failing, damaged := fmt.Sprint(times[3]), fmt.Sprint(times[10])
	ffmpeg, _ := fakeFrameFFmpeg(t, "if [ \"$seek\" = "+failing+" ] && [ -n \"$fast\" ]; then echo boom >&2; exit 1; fi\n"+
		"if [ \"$seek\" = "+damaged+" ] && [ -n \"$fast\" ]; then echo '[hevc @ 0x1] Invalid NAL unit size (0 > 9).' >&2; fi\n")
	frames, err := (ffmpegGenerator{path: ffmpeg}).stashPHashFrames(context.Background(), "scene.mp4", times)
	if err != nil {
		t.Fatalf("frames: %v; a fast-seek damage report after the first fast-seek failure is not Stash's frame", err)
	}
	for index, frame := range frames {
		if frame.slowSeek != (index >= 3) {
			t.Fatalf("frame %d slow seek = %t", index, frame.slowSeek)
		}
	}
	// Damage before the first fast-seek failure is a frame Stash decodes.
	early := fmt.Sprint(times[2])
	ffmpeg, _ = fakeFrameFFmpeg(t, "if [ \"$seek\" = "+failing+" ] && [ -n \"$fast\" ]; then echo boom >&2; exit 1; fi\n"+
		"if [ \"$seek\" = "+early+" ]; then echo '[hevc @ 0x1] Invalid NAL unit size (0 > 9).' >&2; fi\n")
	if _, err := (ffmpegGenerator{path: ffmpeg}).stashPHashFrames(context.Background(), "scene.mp4", times); !errors.Is(err, errMediaDamaged) ||
		!strings.Contains(err.Error(), "frame 2:") {
		t.Fatalf("error = %v, want frame 2 damaged", err)
	}
	// Damage on an accurate seek Stash would make is final.
	ffmpeg, _ = fakeFrameFFmpeg(t, "if [ \"$seek\" = "+failing+" ] && [ -n \"$fast\" ]; then echo boom >&2; exit 1; fi\n"+
		"if [ \"$seek\" = "+damaged+" ] && [ -z \"$fast\" ]; then echo '[hevc @ 0x1] Invalid NAL unit size (0 > 9).' >&2; fi\n")
	if _, err := (ffmpegGenerator{path: ffmpeg}).stashPHashFrames(context.Background(), "scene.mp4", times); !errors.Is(err, errMediaDamaged) ||
		!strings.Contains(err.Error(), "frame 10:") {
		t.Fatalf("error = %v, want frame 10's accurate seek damaged", err)
	}
}

// TestThreadVarianceCheckPassesResourceFailuresThrough fails the one-thread
// decode the ways a host does (a launch error, an OOM kill, a read error)
// and requires the error to come back as it is, never as damage.
func TestThreadVarianceCheckPassesResourceFailuresThrough(t *testing.T) {
	vr := stashPHashSource{duration: 10, layout: videoLayout{codec: "hevc", width: 5760, height: 2880}}
	for name, rule := range map[string]string{
		"exit status":  "if [ \"$threads\" = 1 ]; then echo 'Cannot allocate memory' >&2; exit 1; fi\n",
		"OOM kill":     "if [ \"$threads\" = 1 ]; then kill -9 $$; fi\n",
		"read failure": "if [ \"$threads\" = 1 ]; then echo 'Error opening input: Input/output error' >&2; exit 254; fi\n",
	} {
		t.Run(name, func(t *testing.T) {
			ffmpeg, _ := fakeFrameFFmpeg(t, rule)
			_, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(context.Background(), "scene.mp4", vr)
			if err == nil || errors.Is(err, errMediaDamaged) {
				t.Fatalf("error = %v, want the one-thread failure returned unchanged", err)
			}
			if code, _ := classifyGenerationFailure(err); code == "media_damaged" || code == "media_undecodable" {
				t.Fatalf("a %s was classified %s", name, code)
			}
		})
	}
}

// TestKilledFrameGrabIsATimeoutNotDamage kills a grab at the deadline after
// it printed a damage line; the failure is the deadline.
func TestKilledFrameGrabIsATimeoutNotDamage(t *testing.T) {
	ffmpeg, _ := fakeFrameFFmpeg(t, "echo '[hevc @ 0x1] Invalid NAL unit size (0 > 9).' >&2; sleep 5\n")
	ctx, cancel := context.WithTimeout(context.Background(), 300*time.Millisecond)
	defer cancel()
	_, err := (ffmpegGenerator{path: ffmpeg}).grabStashPHashFrame(ctx, "scene.mp4", 1, false, 0)
	if !errors.Is(err, context.DeadlineExceeded) || errors.Is(err, errMediaDamaged) {
		t.Fatalf("error = %v, want the deadline", err)
	}
	if code, retryable := classifyGenerationFailure(err); code != "generation_timeout" || !retryable {
		t.Fatalf("killed grab = %s/%t, want a retryable generation_timeout", code, retryable)
	}
}

// TestFingerprintBudgetBoundsOnlySourcesWithoutTheCheck holds a flat source
// to the fingerprint budget, while a VR source runs on the job's longer
// deadline.
func TestFingerprintBudgetBoundsOnlySourcesWithoutTheCheck(t *testing.T) {
	ffmpeg, _ := fakeFrameFFmpeg(t, "sleep 1\n")
	output := filepath.Join(t.TempDir(), "phash.json")
	flat := &stashPHashSource{duration: 10, layout: videoLayout{codec: "h264", width: 1920, height: 1080}}
	err := (ffmpegGenerator{path: ffmpeg}).generateFingerprint(context.Background(), "scene.mp4", output,
		GenerateThumbnailParams{DurationMS: 10_000, stashSource: flat, fingerprintBudget: 300 * time.Millisecond})
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("flat source past its budget = %v, want the deadline", err)
	}
}

// fakeProbe writes an FFprobe stand-in that prints body as its JSON output.
func fakeProbe(t *testing.T, body string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffprobe")
	script := "#!/bin/sh\nfor argument do\n  if [ \"$argument\" = -version ]; then echo 'ffprobe version 8.1.2'; exit 0; fi\ndone\n" +
		"printf '%s' '" + body + "'\n"
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func runProbedFingerprint(t *testing.T, probe string, readable bool) *generatedAssetRepositoryStub {
	t.Helper()
	mediaRoot := t.TempDir()
	source := filepath.Join(mediaRoot, "scene.mp4")
	if err := os.WriteFile(source, []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !readable {
		if err := os.Chmod(source, 0); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chmod(source, 0o600) })
	}
	repository := &generatedAssetRepositoryStub{work: storage.GeneratedAssetWork{
		Asset: storage.GeneratedAsset{ID: "fingerprint-asset", Type: "perceptual_fingerprint",
			GeneratorVersion: perceptualFingerprintVersion, Parameters: []byte(`{"durationMS":60000,"intervalMs":10000}`)},
		Locations:  []storage.InspectionLocation{{SourceRoot: mediaRoot, RelativePath: "scene.mp4"}},
		StorageKey: "fingerprint-asset.json", SourceSHA256: mediaSHA256,
	}}
	service := NewWithGenerator(repository, Config{PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(), FFprobePath: probe},
		generatedAssetGeneratorStub{err: errors.New("the generator must not run")})
	_, _ = service.Run(context.Background(), "fingerprint-asset", "job-1")
	return repository
}

// TestFingerprintProbeTellsContentFromAccessFailures probes before any
// attempt. FFprobe's errno failures (permission denied, a missing file) are
// access problems; its invalid-data rejection proves the content invalid
// only when it repeats on a source whose bytes can be read.
func TestFingerprintProbeTellsContentFromAccessFailures(t *testing.T) {
	permission := fakeProbe(t, `{"error":{"code":-13,"string":"Permission denied"}}`)
	if repository := runProbedFingerprint(t, permission, true); repository.failedAssetCode != "source_unreadable" ||
		len(repository.executors) != 0 {
		t.Fatalf("permission denied = %q with executors %v, want source_unreadable before any attempt",
			repository.failedAssetCode, repository.executors)
	}
	invalid := fakeProbe(t, `{"error":{"code":-1094995529,"string":"Invalid data found when processing input"}}`)
	if repository := runProbedFingerprint(t, invalid, true); repository.failedAssetCode != "media_undecodable" ||
		len(repository.executors) != 0 {
		t.Fatalf("a readable source FFprobe rejects twice = %q, want media_undecodable", repository.failedAssetCode)
	}
	if os.Geteuid() == 0 {
		t.Skip("root reads a file without read permission")
	}
	if repository := runProbedFingerprint(t, invalid, false); repository.failedAssetCode != "source_unreadable" {
		t.Fatalf("an unreadable source FFprobe rejects = %q, want source_unreadable", repository.failedAssetCode)
	}
}

// TestBackgroundPHashThreadCap preserves every byte of the fingerprint
// document on the same video fixtures used by the Stash parity suite.
func TestBackgroundPHashThreadCap(t *testing.T) {
	ffmpeg := requireTool(t, "VELVET_FFMPEG_PATH", "ffmpeg")
	ffprobe := requireTool(t, "VELVET_FFPROBE_PATH", "ffprobe")
	generator := ffmpegGenerator{path: ffmpeg, probePath: ffprobe}
	fixtures, err := filepath.Glob("../stashparity/testdata/fixtures/*")
	if err != nil {
		t.Fatal(err)
	}
	checkedHEVC := false
	for _, input := range fixtures {
		switch filepath.Ext(input) {
		case ".mkv", ".mp4":
		default:
			continue
		}
		info, err := os.Stat(input)
		if err != nil {
			t.Fatal(err)
		}
		if info.Size() <= 8 {
			continue // Stash refuses to fingerprint this fixture.
		}
		checkedHEVC = checkedHEVC || strings.Contains(input, "hevc")
		t.Run(filepath.Base(input), func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), 40*time.Second)
			defer cancel()
			out := filepath.Join(t.TempDir(), "fingerprint.json")
			params := GenerateThumbnailParams{AssetType: string(storage.SeekAssetFingerprint)}
			var reference []byte
			for _, threads := range []int{0, 4, 1} {
				runCtx := ctx
				if threads > 0 {
					runCtx = mediaexec.WithThreadLimit(ctx, threads)
				}
				if err := generator.generateFingerprint(runCtx, input, out, params); err != nil {
					t.Fatalf("pHash with %d threads: %v", threads, err)
				}
				actual, err := os.ReadFile(out)
				if err != nil {
					t.Fatal(err)
				}
				if threads == 0 {
					reference = actual
				} else if !slices.Equal(actual, reference) {
					t.Fatalf("fingerprint with %d threads = %s, uncapped = %s", threads, actual, reference)
				}
			}
		})
	}
	if !checkedHEVC {
		t.Fatal("no HEVC fixture was checked")
	}
}

func TestSingleThreadPHashUsesTheReferenceDecodeOnce(t *testing.T) {
	source := stashPHashSource{duration: 10, layout: videoLayout{codec: "hevc", width: 3840, height: 2160}}
	var reference uint64
	for _, threads := range []int{4, 1} {
		ffmpeg, log := fakeFrameFFmpeg(t, "")
		ctx := mediaexec.WithThreadLimit(t.Context(), threads)
		got, err := (ffmpegGenerator{path: ffmpeg}).sampleStashVideoPHash(ctx, "video.mp4", source)
		if err != nil {
			t.Fatal(err)
		}
		want := stashPHashFrameCount
		if threads == 4 {
			reference = got
			want *= 2
		}
		if got != reference || len(fakeCalls(t, log)) != want {
			t.Fatalf("threads=%d got hash %x and %d grabs, want %x and %d", threads, got, len(fakeCalls(t, log)), reference, want)
		}
	}
}

func TestFailedFirstSampleBoundsSpeculativeDecodes(t *testing.T) {
	times := stashPHashFrameTimes(10)
	ffmpeg, log := fakeFrameFFmpeg(t, fmt.Sprintf("if [ \"$seek\" = %s ]; then exit 1; fi\n", fmt.Sprint(times[0])))
	_, errs := (ffmpegGenerator{path: ffmpeg}).grabStashPHashFrames(t.Context(), "video.mp4", times, false, 0, 1, func(int) bool { return true })
	if !errors.Is(errs[0], errStashFrameFailed) || len(fakeCalls(t, log)) != 1 {
		t.Fatalf("first error %v, grabs %v", errs[0], fakeCalls(t, log))
	}
}

func TestFingerprintPlaybackWait(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	if err := waitForPlayback(ctx, nil); err != nil {
		t.Fatal(err)
	}
	calls := 0
	if err := waitForPlayback(ctx, func() time.Duration { calls++; return time.Millisecond }); err != nil || calls != 1 {
		t.Fatalf("wait repeated or failed: calls=%d err=%v", calls, err)
	}
	if err := waitForPlayback(ctx, func() time.Duration { cancel(); return time.Hour }); !errors.Is(err, context.Canceled) {
		t.Fatalf("wait ignored cancellation: %v", err)
	}
}
