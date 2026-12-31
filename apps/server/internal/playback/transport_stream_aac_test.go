package playback

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

const transportPacket = 188

// TestTransportStreamAACPlays plays transport streams with AAC by the plan Velvet makes for them and decodes the
// sound of the finished segments.
func TestTransportStreamAACPlays(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	film := func(t *testing.T, sound string, extra ...string) []byte {
		t.Helper()
		path := filepath.Join(t.TempDir(), "film.ts")
		arguments := append([]string{"-v", "error", "-f", "lavfi", "-i", "testsrc2=size=160x90:rate=25:duration=4",
			"-f", "lavfi", "-i", sound, "-c:v", "libx264", "-g", "25", "-keyint_min", "25", "-sc_threshold", "0",
			"-pix_fmt", "yuv420p", "-c:a", "aac"}, extra...)
		if output, err := exec.Command(ffmpeg, append(arguments, path)...).CombinedOutput(); err != nil {
			t.Fatalf("create fixture: %v %s", err, output)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return content
	}
	const mono = "sine=frequency=440:sample_rate=48000:duration=4"
	const surround = "aevalsrc=sin(2764*t)|sin(3456*t)|sin(4147*t)|sin(377*t)|sin(4838*t)|sin(5529*t):c=5.1:s=48000:d=4"
	for _, test := range []struct {
		name, file, purpose string
		content             func(*testing.T) []byte
		channels            int
	}{
		{name: "AAC-LC", content: func(t *testing.T) []byte { return film(t, mono) }, channels: 1},
		{name: "AAC-LC in m2ts", file: "film.m2ts", content: func(t *testing.T) []byte {
			return film(t, mono, "-mpegts_m2ts_mode", "1")
		}, channels: 1},
		{name: "download", purpose: storage.PlaybackPurposeDownload,
			content: func(t *testing.T) []byte { return film(t, mono) }, channels: 1},
		{name: "5.1", content: func(t *testing.T) []byte { return film(t, surround) }, channels: 6},
		// 2 s of noise. Few builds of FFmpeg can encode HE-AAC, so the file is kept.
		{name: "HE-AAC", content: func(t *testing.T) []byte {
			content, err := os.ReadFile("testdata/transport/he-aac.ts")
			if err != nil {
				t.Fatal(err)
			}
			return content
		}, channels: 2},
		{name: "AAC in LATM", content: func(t *testing.T) []byte { return film(t, mono, "-mpegts_flags", "latm") }, channels: 1},
		{name: "stereo, then 5.1", content: func(t *testing.T) []byte {
			return append(film(t, mono, "-ac", "2"), film(t, surround, "-output_ts_offset", "4")...)
		}, channels: 2},
		{name: "packets lost", content: func(t *testing.T) []byte {
			content := film(t, mono)
			middle := len(content) / transportPacket / 2 * transportPacket
			return bytes.Join([][]byte{content[2*transportPacket : middle], content[middle+6*transportPacket:]}, nil)
		}, channels: 1},
		{name: "starts within a picture", content: func(t *testing.T) []byte {
			content := film(t, mono)
			return content[(len(content)/transportPacket/5+3)*transportPacket:]
		}, channels: 1},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			source, name := t.TempDir(), "film.ts"
			if test.file != "" {
				name = test.file
			}
			input := filepath.Join(source, name)
			content := test.content(t)
			if err := os.WriteFile(input, content, 0o600); err != nil {
				t.Fatal(err)
			}
			joined := playTransportStream(t, ffmpeg, ffprobe, input, content, test.purpose)
			if got, want := probeSound(t, ffprobe, joined), fmt.Sprintf("aac,LC,48000,%d", test.channels); got != want {
				t.Errorf("sound %q, want %q", got, want)
			}
			if output, err := exec.Command(ffmpeg, "-v", "error", "-i", joined, "-map", "0:a", "-f", "null", "-").
				CombinedOutput(); err != nil || len(output) != 0 {
				t.Errorf("the finished sound does not decode: %v %s", err, output)
			}
		})
	}
}

func probeSound(t *testing.T, ffprobe, path string) string {
	t.Helper()
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "a:0", "-show_entries",
		"stream=codec_name,profile,sample_rate,channels", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	line, _, _ := strings.Cut(string(output), "\n")
	return strings.TrimRight(strings.TrimSpace(line), ",")
}

// playTransportStream packages input by the plan its inspection gives for a browser, and returns the finished segments
// as one file.
func playTransportStream(t *testing.T, ffmpeg, ffprobe, input string, content []byte, purpose string) string {
	t.Helper()
	output, err := exec.Command(ffprobe, "-v", "error", "-show_entries", "format=duration", "-of", "csv=p=0", input).Output()
	if err != nil {
		t.Fatal(err)
	}
	seconds, err := strconv.ParseFloat(strings.TrimSpace(string(output)), 64)
	if err != nil {
		t.Fatal(err)
	}
	codec, _, _ := strings.Cut(probeSound(t, ffprobe, input), ",")
	plan, ok := transcode.Resolve(transcode.Source{Container: "mpegts", VideoCodec: "h264", AudioCodec: codec,
		Width: 160, Height: 90}, transcode.Client{Containers: []string{"mp4"}, VideoCodecs: []string{"h264"},
		AudioCodecs: []string{"aac"}, MaxBitrate: 200_000_000, AllowRemux: true, AllowTranscode: true})
	if !ok || plan.Video.Action != transcode.ActionCopy {
		t.Fatalf("unexpected plan %#v ok=%t", plan, ok)
	}
	plan.ExpectedDurationMS = int64(seconds * 1000)
	encoded, err := json.Marshal(plan)
	if err != nil {
		t.Fatal(err)
	}
	repository := &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{Intent: string(plan.Intent), Executor: "none", StreamPlanJSON: string(encoded),
				Purpose: purpose},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: filepath.Dir(input), RelativePath: filepath.Base(input)}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2),
	}
	root := t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: ffmpeg, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "film"); err != nil {
		t.Fatal(err)
	}
	select {
	case <-repository.done:
	case <-repository.failures:
		t.Fatal("the film was not played")
	case <-time.After(60 * time.Second):
		t.Fatal("the package neither completed nor failed")
	}
	joined := filepath.Join(t.TempDir(), "joined.mp4")
	writeJoined(t, joined, root, append(repository.byKind("film", "init"), repository.byKind("film", "segment")...)...)
	return joined
}
