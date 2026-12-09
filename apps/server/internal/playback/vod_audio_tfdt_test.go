package playback

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscode"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// fragmentDecodeTimes are the baseMediaDecodeTime of every tfdt in an MP4
// fragment, in file order.
func fragmentDecodeTimes(t *testing.T, data []byte) []uint64 {
	t.Helper()
	var times []uint64
	var walk func(body []byte)
	walk = func(body []byte) {
		for offset := 0; offset+8 <= len(body); {
			size, header := int(binary.BigEndian.Uint32(body[offset:])), 8
			kind := string(body[offset+4 : offset+8])
			if size == 1 {
				size, header = int(binary.BigEndian.Uint64(body[offset+8:])), 16
			}
			if size < header || offset+size > len(body) {
				t.Fatalf("malformed box %q", kind)
			}
			payload := body[offset+header : offset+size]
			switch kind {
			case "moof", "traf":
				walk(payload)
			case "tfdt":
				if payload[0] == 1 {
					times = append(times, binary.BigEndian.Uint64(payload[4:12]))
				} else {
					times = append(times, uint64(binary.BigEndian.Uint32(payload[4:8])))
				}
			}
			offset += size
		}
	}
	walk(data)
	return times
}

// TestVODFragmentsNeverCarryNegativeDecodeTimes: with encoded AAC, an
// on-demand run from the start and one restarted at a far segment write no
// tfdt with its top bit set (strict MP4 readers refuse it). Copied AAC is
// packaged as EVENT, keeps the muxer's own shift and gets no drop.
func TestVODFragmentsNeverCarryNegativeDecodeTimes(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	if !mediaexec.SupportsNegativeAudioDrop(context.Background(), ffmpeg) {
		t.Skip("this FFmpeg has no noise drop expression")
	}
	source := t.TempDir()
	input := filepath.Join(source, "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "30", "-c:v", "libx264", "-g", "75",
		"-keyint_min", "75", "-sc_threshold", "0", "-force_key_frames", "4.4,7.12,10,13.36,13.88,19.6,25.04",
		"-bf", "2", "-pix_fmt", "yuv420p", "-c:a", "aac", "-shortest", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	content, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	for _, audio := range []transcode.Action{transcode.ActionCopy, transcode.ActionTranscode} {
		t.Run(string(audio), func(t *testing.T) {
			t.Parallel()
			wrapper := filepath.Join(t.TempDir(), "ffmpeg-slow")
			invocations := filepath.Join(t.TempDir(), "invocations")
			// Real time for packaging runs, so a far segment restarts.
			if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellQuote(invocations)+
				"\ncase \"$*\" in *framecrc*|*-h\\ bsf=noise*) exec "+shellQuote(ffmpeg)+" \"$@\";; esac\nexec "+
				shellQuote(ffmpeg)+" -re \"$@\"\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentDirect,
				Video:              transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
				Audio:              transcode.Stream{Action: audio, SourceCodec: "aac", OutputCodec: "aac"},
				Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
				ExpectedDurationMS: 30_000})
			repository := &vodRepository{
				deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
					Session: storage.PlaybackSession{ID: "copy", Intent: "direct", Executor: "none", SceneID: "scene",
						EditionID: "edition", StreamPlanJSON: string(plan)},
					SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(content)),
					Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
				}},
				resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
				published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2),
			}
			root := t.TempDir()
			service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
				RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true,
				Demand: NewDemandTracker()})
			if err != nil {
				t.Fatal(err)
			}
			defer service.Close()
			if err := service.Start(context.Background(), "copy-a"); err != nil {
				t.Fatal(err)
			}
			media := readVODResource(t, root, waitForVODMedia(t, repository, "copy-a"))
			ids := vodSegmentIDs(t, media)
			vod := audio == transcode.ActionTranscode
			if strings.Contains(media, "#EXT-X-PLAYLIST-TYPE:VOD") != vod {
				t.Fatalf("on-demand %t, want %t:\n%s", !vod, vod, media)
			}
			for attempt := 0; vod; attempt++ {
				err := service.AwaitSegment(context.Background(), "copy-a", ids[8])
				if err == nil {
					break
				}
				if !errors.Is(err, ErrSegmentPending) || attempt == 4 {
					t.Fatalf("far segment: %v", err)
				}
			}
			select {
			case <-repository.done:
			case id := <-repository.failures:
				t.Fatalf("playback %s failed", id)
			case <-time.After(90 * time.Second):
				t.Fatal("the on-demand package never completed")
			}
			segments := repository.byKind("copy-a", "segment")
			if len(segments) == 0 || (vod && len(segments) != 10) {
				t.Fatalf("%d segments", len(segments))
			}
			for _, segment := range segments {
				data, err := os.ReadFile(filepath.Join(root, segment.StorageKey))
				if err != nil {
					t.Fatal(err)
				}
				times := fragmentDecodeTimes(t, data)
				if len(times) == 0 {
					t.Fatalf("segment %d has no tfdt", segment.SequenceNumber)
				}
				for _, value := range times {
					if value>>63 != 0 {
						t.Fatalf("segment %d: tfdt %d has its top bit set", segment.SequenceNumber, value)
					}
				}
			}
			runs, _ := os.ReadFile(invocations)
			if vod && (!strings.Contains(string(runs), "-ss 25.041") || strings.Count(string(runs), "noise=drop=lt(pts") < 2) {
				t.Fatalf("no restart, or a run without the drop:\n%s", runs)
			}
			if !vod && strings.Contains(string(runs), "noise=drop") {
				// An EVENT package keeps the muxer's own shift and is left alone.
				t.Fatalf("a package that is not on demand got the drop:\n%s", runs)
			}
		})
	}
}

// TestRemoteWorkersWithoutTheDropGetTheirOldArguments: a worker whose FFmpeg
// lacks the noise drop expression is sent the run without it.
func TestRemoteWorkersWithoutTheDropGetTheirOldArguments(t *testing.T) {
	t.Parallel()
	arguments := append([]string{"-i", mediaexec.RemoteSourceInput, "-c:a", "aac"}, mediaexec.NegativeAudioDropArgs...)
	arguments = append(arguments, "-f", "hls", "media.m3u8")
	for _, test := range []struct {
		worker string
		drop   bool
	}{{"old1", false}, {"new1", true}} {
		runner := &fakeRemoteRunner{featureless: map[string]bool{"old1": true},
			start: func(context.Context, remotetranscode.Job) (*hardwarestall.Command, error) {
				return nil, remotetranscode.ErrUnavailable
			}}
		service := &DeliveryService{config: DeliveryConfig{Remote: runner}}
		watch := ffmpegWatch{outputRoot: t.TempDir(), remote: &remoteRun{worker: test.worker, executor: "software"}}
		if err := service.superviseFFmpeg(t.Context(), slices.Clone(arguments), watch); !errors.Is(err, remotetranscode.ErrUnavailable) {
			t.Fatalf("%s: %v", test.worker, err)
		}
		jobs := runner.recorded()
		if len(jobs) != 1 || mediaexec.HasNegativeAudioDrop(jobs[0].Arguments) != test.drop {
			t.Fatalf("%s: jobs %+v; want the drop %t", test.worker, jobs, test.drop)
		}
	}
}
