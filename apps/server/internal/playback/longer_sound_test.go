package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// longerSoundCase plays a file of 4 s of picture as copied video, with ffmpeg and ffprobe replaced where a shell
// script is given ($REAL is the program it stands for).
type longerSoundCase struct {
	name            string
	sound           float64
	container       string
	offset          int // When the file's own time begins (s).
	audio           transcode.Action
	purpose         string
	startMS         int64
	statedMS        int64 // The catalog's length, where it is not the longest stream's.
	ffmpeg, ffprobe string
	reads           int // How often the source's end is read.
	accepted        bool
}

// ffmpegRun lets a script change packaging runs alone, not questions about FFmpeg's options.
func ffmpegRun(body string) string {
	return `case " $* " in *" -i "*) ` + body + ` ;; *) exec "$REAL" "$@" ;; esac`
}

func ffprobeEnd(body string) string {
	return `case " $* " in *" -read_intervals "*) ` + body + ` ;; *) exec "$REAL" "$@" ;; esac`
}

func TestCopiedPackageWithLongerSound(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	const over, under = longerSoundMaxMS/1000.0 + 0.3, longerSoundMaxMS/1000.0 - 0.2
	for _, test := range []longerSoundCase{
		{name: "0.9 s, as before", sound: 4.9, accepted: true},
		{name: "1.2 s", sound: 5.2, reads: 1, accepted: true},
		{name: "2 s", sound: 6, reads: 1, accepted: true},
		{name: "just under the limit", sound: 4 + under, reads: 1, accepted: true},
		{name: "Matroska", sound: 6, container: "mkv", reads: 1, accepted: true},
		// With converted sound: AAC cannot be copied out of a transport stream.
		{name: "transport stream", sound: 6, container: "ts", audio: transcode.ActionTranscode, reads: 1, accepted: true},
		{name: "does not start at 0", sound: 6, container: "ts", offset: 20, audio: transcode.ActionTranscode, reads: 1,
			accepted: true},
		{name: "converted sound", sound: 6, audio: transcode.ActionTranscode, reads: 1, accepted: true},
		{name: "download", sound: 6, purpose: storage.PlaybackPurposeDownload, reads: 1, accepted: true},
		{name: "from a later start", sound: 6, startMS: 2_000, reads: 1, accepted: true},

		// Over the limit the source is not read, so the refusal comes as early as it always did.
		{name: "just over the limit", sound: 4 + over},
		{name: "30 s", sound: 34},
		// The source went away in the middle and FFmpeg said nothing and ended with 0.
		{name: "source lost during the copy", sound: 5.5, ffmpeg: ffmpegRun(`exec "$REAL" -t 2.2 "$@"`), reads: 1},
		{name: "source lost early in the copy", sound: 6, ffmpeg: ffmpegRun(`exec "$REAL" -t 1 "$@"`)},
		{name: "FFmpeg printed an error", sound: 6,
			ffmpeg: ffmpegRun(`echo "Error during demuxing: Input/output error" >&2; exec "$REAL" "$@"`)},
		{name: "FFmpeg killed", sound: 6, ffmpeg: ffmpegRun(`"$REAL" "$@"; kill -9 $$`)},
		{name: "sound is short too", sound: 4, statedMS: 6_000, reads: 1},
		{name: "end unreadable", sound: 6, ffprobe: ffprobeEnd("exit 1"), reads: 1},
		{name: "end read with an error", sound: 6,
			ffprobe: ffprobeEnd(`echo "Read error" >&2; exec "$REAL" "$@"`), reads: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			accepted, reads := playLongerSound(t, ffmpeg, ffprobe, test)
			if accepted != test.accepted || reads != test.reads {
				t.Fatalf("accepted %v after %d reads of the source's end, want %v after %d", accepted, reads,
					test.accepted, test.reads)
			}
		})
	}
}

func playLongerSound(t *testing.T, ffmpeg, ffprobe string, test longerSoundCase) (accepted bool, reads int) {
	t.Helper()
	source, tools := t.TempDir(), t.TempDir()
	name := "film." + test.container
	if test.container == "" {
		name = "film.mp4"
	}
	input := filepath.Join(source, name)
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=4",
		"-f", "lavfi", "-i", fmt.Sprintf("sine=frequency=440:sample_rate=48000:duration=%.3f", test.sound),
		"-c:v", "libx264", "-g", "25", "-keyint_min", "25", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
		"-c:a", "aac", "-output_ts_offset", fmt.Sprint(test.offset), input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	content, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	log := filepath.Join(tools, "reads")
	tool := func(name, real, body string) string {
		if body == "" {
			body = `exec "$REAL" "$@"`
		}
		path := filepath.Join(tools, name)
		script := "#!/bin/sh\nREAL='" + real + "'\ncase \" $* \" in *\" -read_intervals \"*) echo read >>'" + log + "' ;; esac\n" + body + "\n"
		if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
		return path
	}
	audio := transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "aac", OutputCodec: "aac"}
	if test.audio != "" {
		audio.Action = test.audio
	}
	stated := test.statedMS
	if stated == 0 {
		stated = int64(test.sound * 1000)
	}
	plan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
		Video: transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio: audio, Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: stated})
	if err != nil {
		t.Fatal(err)
	}
	repository := &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: "direct", Executor: "none", StreamPlanJSON: string(plan),
				Purpose: test.purpose, StartPositionMS: test.startMS},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: name}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2),
	}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: tool("ffmpeg", ffmpeg, test.ffmpeg),
		FFprobePath: tool("ffprobe", ffprobe, test.ffprobe), RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(),
		Timeout: 2 * time.Minute, Concurrency: 1, VOD: true})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "film"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.done:
		accepted = true
	case <-repository.failures:
	case <-time.After(60 * time.Second):
		t.Fatal("the package neither completed nor failed")
	}
	recorded, err := os.ReadFile(log)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return accepted, strings.Count(string(recorded), "read\n")
}

// Packets with side data end with a comma more, one the edit list drops does not count, the last picture shown need not
// be the last packet, and the file's own start is taken off.
func TestSourceEndsReadsEveryPacket(t *testing.T) {
	service := &DeliveryService{config: DeliveryConfig{FFprobePath: fakeFFprobe(t, `cat <<'END'
packet,video,5.280000,0.040000,K__
packet,audio,7.360000,0.020000,K__
packet,video,5.360000,0.040000,___,
packet,video,5.320000,0.040000,___
packet,video,9.000000,0.040000,_D_,
packet,audio,7.380000,0.020000,K__,
format,1.400000
END`)}}
	picture, sound, err := service.sourceEnds(context.Background(), "film.ts", 6_000)
	if err != nil || picture != 4_000 || sound != 6_000 {
		t.Fatalf("picture ends at %d ms, sound at %d ms, want 4000 and 6000: %v", picture, sound, err)
	}
}

// A converted picture's source is not read, a read that takes too long refuses the package, and one cut off by a
// cancel is a cancel.
func TestLongerSoundReadIsBounded(t *testing.T) {
	previous := sourceEndTimeout
	sourceEndTimeout = 300 * time.Millisecond
	defer func() { sourceEndTimeout = previous }()
	for _, test := range []struct {
		name          string
		video         transcode.Action
		cancel, reads bool
		want          error
	}{
		{name: "converted picture", video: transcode.ActionTranscode, want: errHLSPackageShort},
		{name: "slow read", video: transcode.ActionCopy, reads: true, want: errHLSPackageShort},
		{name: "canceled", video: transcode.ActionCopy, cancel: true, want: context.Canceled},
	} {
		t.Run(test.name, func(t *testing.T) {
			plan, err := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: test.video, OutputCodec: "h264"},
				Audio: transcode.Stream{Action: transcode.ActionCopy, OutputCodec: "aac"}, ExpectedDurationMS: 6_000})
			if err != nil {
				t.Fatal(err)
			}
			read := filepath.Join(t.TempDir(), "read")
			service := &DeliveryService{config: DeliveryConfig{FFprobePath: fakeFFprobe(t, "echo read >'"+read+"'; exec sleep 5")}}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			if test.cancel {
				cancel()
			}
			began := time.Now()
			err = service.validateLongerSound(ctx, "film.mp4", t.TempDir(), storage.PlaybackSession{StreamPlanJSON: string(plan)},
				errHLSPackageShort)
			if !errors.Is(err, test.want) || time.Since(began) > 4*time.Second {
				t.Fatalf("%v after %s, want %v", err, time.Since(began), test.want)
			}
			if _, err := os.Stat(read); (err == nil) != test.reads {
				t.Fatalf("source read: %v, want %v", err == nil, test.reads)
			}
		})
	}
}
