package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"image"
	"image/jpeg"
	"log/slog"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// spritePassRule makes the fake FFmpeg a sprite's three kinds of run:
// the tile mux writes its output; the single pass (its output
// is the frame-%04d.jpg pattern) runs pass, a shell fragment with the
// pattern's directory in $dir and the tile writer put; and a per-tile grab
// writes its tile. Every run is logged to args.log.
func spritePassRule(pass string) string {
	return logArgsRule +
		"for last do :; done\n" +
		"case \"$*\" in *tile=*) printf x > \"$last\"; exit 0;; esac\n" +
		"put() { printf x > \"$dir/$(printf frame-%04d.jpg \"$1\")\"; }\n" +
		"case \"$last\" in *%04d.jpg) dir=$(dirname \"$last\")\n" + pass + "\n;; esac\n" +
		"printf x > \"$last\"; exit 0\n"
}

// writeTiles is a pass fragment that writes tiles 0 to count-1, pausing
// between them, then runs then.
func writeTiles(count int, pause, then string) string {
	return fmt.Sprintf("i=0; while [ $i -lt %d ]; do sleep %s; put $i; i=$((i+1)); done; %s", count, pause, then)
}

// spriteCalls splits a fake's logged runs into single passes and per-tile
// grabs.
func spriteCalls(t *testing.T, ffmpeg string) (passes, tiles int) {
	t.Helper()
	for _, call := range argsLog(t, ffmpeg) {
		switch {
		case strings.Contains(call, "fps=fps="):
			passes++
		case strings.Contains(call, " -ss "):
			tiles++
		}
	}
	return passes, tiles
}

// captureInfo sends the default logger's Info records and above to a buffer.
func captureInfo(t *testing.T) *lockedBuffer {
	t.Helper()
	buffer := &lockedBuffer{}
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(buffer, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return buffer
}

// passableSource is a source the single pass is made for (spriteLoopReason):
// the fakes have no FFprobe to read it from.
var passableSource = hwgraph.Source{Codec: "h264"}

// passableSoftware is a software generator whose source the single pass is
// made for.
func passableSoftware(ffmpeg string) ffmpegGenerator {
	return ffmpegGenerator{path: ffmpeg, source: passableSource}
}

// passableHardware is stalledHardwareGenerator with a source the single pass
// is made for.
func passableHardware(ffmpeg string, breaker *hardwareDecodeBreaker) ffmpegGenerator {
	generator := stalledHardwareGenerator(ffmpeg, breaker)
	generator.source = passableSource
	return generator
}

// fastSpritePassPolls makes a hardware single pass look for new tiles often,
// for stall timeouts of a fraction of a second.
func fastSpritePassPolls(t *testing.T) {
	t.Helper()
	previous := spritePassPollInterval
	spritePassPollInterval = 20 * time.Millisecond
	t.Cleanup(func() { spritePassPollInterval = previous })
}

// TestSpriteSinglePassArguments pins the single pass's command on software
// and on a backend that scales on the GPU: one input with no seek, key
// frames only, every packet read (no -discard, which mis-times MP4 key
// frames), select then fps before the scaler, every tile from tile 0. The select expression is quoted for FFmpeg's filtergraph parser,
// in one argv element: no shell sees it.
func TestSpriteSinglePassArguments(t *testing.T) {
	params := GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 10_000, Columns: 20, Rows: 20}
	software := strings.Join(spriteSinglePassArgs(ffmpegGenerator{path: "ffmpeg"}, "scene.mp4", "dir", params), " ")
	pick := "select='if(isnan(prev_selected_t),1,gt(floor(t*1000/10000),floor(prev_selected_t*1000/10000)))'," +
		"fps=fps=1000/10000:round=down:eof_action=pass:start_time=0,"
	want := "-nostdin -v error -threads 4 -skip_frame nokey -i scene.mp4 -vf " + pick +
		"scale=160:90:force_original_aspect_ratio=decrease,pad=160:90:(ow-iw)/2:(oh-ih)/2 " +
		"-frames:v 400 -start_number 0 -q:v 3 -y " + filepath.Join("dir", "frame-%04d.jpg")
	if software != want {
		t.Fatalf("software single pass =\n%s\nwant\n%s", software, want)
	}
	vaapi := ffmpegGenerator{path: "ffmpeg", hwaccel: "vaapi", device: "/dev/dri/renderD128"}
	hardware := strings.Join(spriteSinglePassArgs(vaapi, "scene.mp4", "dir", params), " ")
	want = "-nostdin -v error -threads 1 -hwaccel vaapi -hwaccel_device /dev/dri/renderD128 -hwaccel_output_format vaapi " +
		"-skip_frame nokey -i scene.mp4 -vf " + pick +
		"scale_vaapi=w=160:h=90:force_original_aspect_ratio=decrease:force_divisible_by=2:format=nv12,hwdownload,format=nv12," +
		"pad=160:90:(ow-iw)/2:(oh-ih)/2 -frames:v 400 -start_number 0 -q:v 3 -y " + filepath.Join("dir", "frame-%04d.jpg")
	if hardware != want {
		t.Fatalf("VAAPI single pass =\n%s\nwant\n%s", hardware, want)
	}
	arguments := spriteSinglePassArgs(ffmpegGenerator{path: "ffmpeg"}, "scene.mp4", "dir", params)
	for index, argument := range arguments {
		if argument == "-vf" && !strings.HasPrefix(arguments[index+1], "select='if(") {
			t.Fatalf("the filter is not one argv element starting with the quoted select: %q", arguments[index+1])
		}
	}
}

// TestSpriteSinglePassSharesEveryBackendsTileGraph holds the single pass to
// the per-tile graph on every backend and build the graph table pins: the
// same decode options (frames kept on the GPU wherever it scales) and the
// same scale and pad, with select and fps in front. No backend has a branch
// of its own.
func TestSpriteSinglePassSharesEveryBackendsTileGraph(t *testing.T) {
	params := GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 2_500, Columns: 4, Rows: 3}
	for _, row := range graphTableRows() {
		t.Run(row.name, func(t *testing.T) {
			generator := ffmpegGenerator{path: "ffmpeg", hwaccel: row.hwaccel, device: row.device, build: row.build,
				source: row.source}
			tile := spriteFrameArgs(generator, "in.mp4", "tile.jpg", 12.5, params)
			pass := spriteSinglePassArgs(generator, "in.mp4", "dir", params)
			cut := func(arguments []string) ([]string, string) {
				for index, argument := range arguments {
					if argument == "-skip_frame" {
						filter := ""
						for at := index; at+1 < len(arguments); at++ {
							if arguments[at] == "-vf" {
								filter = arguments[at+1]
							}
						}
						return arguments[:index], filter
					}
				}
				t.Fatalf("no -skip_frame in %q", arguments)
				return nil, ""
			}
			tileHead, tileFilter := cut(tile)
			passHead, passFilter := cut(pass)
			if strings.Join(tileHead, " ") != strings.Join(passHead, " ") {
				t.Fatalf("decode options differ:\n tile %q\n pass %q", tileHead, passHead)
			}
			if passFilter != spriteSinglePassPick(2_500)+","+tileFilter {
				t.Fatalf("pass filter %q, tile filter %q", passFilter, tileFilter)
			}
			if strings.Contains(strings.Join(pass, " "), " -ss ") {
				t.Fatalf("the single pass seeks: %q", pass)
			}
		})
	}
}

// TestSpritePassCompleteRule is the end-of-file rule: a pass short of the
// source's tiles by no more than spriteKeyframeTailMS of slots, and by no
// more than a tenth of them (at least one), reached the end; one short by
// more, or with an unknown duration, may have stopped early.
func TestSpritePassCompleteRule(t *testing.T) {
	for _, test := range []struct {
		name                          string
		written, durationMS, interval int64
		columns, rows                 int64
		complete                      bool
	}{
		{"every tile", 400, 4_000_000, 10_000, 20, 20, true},
		{"every tile, duration unknown", 4, 0, 1_000, 2, 2, true},
		{"short, duration unknown", 3, 0, 1_000, 2, 2, false},
		{"nothing written", 0, 10_000, 1_000, 4, 4, false},
		{"every tile the source has", 10, 10_000, 1_000, 4, 4, true},
		{"one slot short of a source longer than the sprite", 3, 400_000, 1_000, 2, 2, true},
		{"two slots short of a source longer than the sprite", 2, 400_000, 1_000, 2, 2, false},
		{"short by the 20s tail at 1s", 380, 400_000, 1_000, 20, 20, true},
		{"short by one more than the tail at 1s", 379, 400_000, 1_000, 20, 20, false},
		{"short by one slot at a long interval", 99, 6_000_000, 60_000, 10, 10, true},
		{"short by two slots at a long interval", 98, 6_000_000, 60_000, 10, 10, false},
		{"a tenth of a 40s source at 1s", 36, 40_000, 1_000, 8, 5, true},
		{"more than a tenth of a 40s source at 1s", 35, 40_000, 1_000, 8, 5, false},
		{"a 30s source at 3s may miss one of its 10 slots", 9, 30_000, 3_000, 5, 2, true},
		{"but not two", 8, 30_000, 3_000, 5, 2, false},
		{"a 20s source at 3s may miss one of its 7 slots", 6, 20_000, 3_000, 4, 3, true},
		{"a 20s source at 3s with one tile ended early", 1, 20_000, 3_000, 4, 3, false},
		{"three tiles of a 30s source at 3s ended early", 3, 30_000, 3_000, 5, 2, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			params := GenerateThumbnailParams{DurationMS: test.durationMS, IntervalMS: test.interval,
				Columns: test.columns, Rows: test.rows}
			if got := spritePassComplete(test.written, params); got != test.complete {
				t.Fatalf("complete(%d) = %t, want %t", test.written, got, test.complete)
			}
		})
	}
}

// TestASpriteSinglePassFillsItsTailWithBlankTiles: a complete pass that ends
// before the last tile (the source ended) blanks the rest, and runs no tile
// on its own.
func TestASpriteSinglePassFillsItsTailWithBlankTiles(t *testing.T) {
	logs := captureInfo(t)
	ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(37, "0", "exit 0")))
	directory := t.TempDir()
	params := GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: 1_000, Columns: 8, Rows: 5, DurationMS: 40_000}
	pass, err := passableSoftware(ffmpeg).spriteSinglePass(context.Background(), "scene.mp4", directory, params)
	if err != nil || pass.written != 37 || pass.fallback != "" {
		t.Fatalf("pass = %+v, %v; want 37 tiles and no fallback", pass, err)
	}
	if err := passableSoftware(ffmpeg).generateSprite(context.Background(), "scene.mp4",
		filepath.Join(t.TempDir(), "sprite.jpg"), params); err != nil {
		t.Fatal(err)
	}
	if passes, tiles := spriteCalls(t, ffmpeg); passes != 2 || tiles != 0 {
		t.Fatalf("passes %d, tiles %d; want single passes only", passes, tiles)
	}
	if strings.Contains(logs.String(), "fell back") {
		t.Fatalf("a complete pass logged a fallback: %s", logs)
	}
	// The blanks are real tiles the mux can read.
	for index := int64(37); index < 40; index++ {
		if err := writeBlankSpriteFrame(spriteFramePath(directory, index), 32, 18); err != nil {
			t.Fatal(err)
		}
	}
	if written := spriteFramesWritten(directory, 40); written != 40 {
		t.Fatalf("written after blanking = %d", written)
	}
}

// TestASpriteSinglePassFallsBackToEachTile covers every fallback trigger, on
// software and on a GPU: the pass exits non-zero with no GPU error, writes no
// first tile, or ends clearly short of the source's duration. The partial
// frames are cleared, every tile is grabbed on its own, the sprite is made,
// and one Info line says why.
func TestASpriteSinglePassFallsBackToEachTile(t *testing.T) {
	params := GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: 1_000, Columns: 8, Rows: 5, DurationMS: 40_000}
	for _, test := range []struct {
		name, pass, reason string
		written            int
	}{
		{"exits non-zero", writeTiles(3, "0", "echo 'Conversion failed!' >&2; exit 1"), "reason=ffmpeg_failed", 3},
		{"no first tile", "exit 0", "reason=no_first_tile", 0},
		{"ends short", writeTiles(5, "0", "exit 0"), "reason=ended_short", 5},
	} {
		for _, backend := range []struct {
			name      string
			generator func(string) ffmpegGenerator
		}{
			{"software", passableSoftware},
			{"vaapi", func(ffmpeg string) ffmpegGenerator {
				return passableHardware(ffmpeg, &hardwareDecodeBreaker{shared: hardwarestall.New(0),
					stallTimeout: time.Minute})
			}},
		} {
			t.Run(test.name+"/"+backend.name, func(t *testing.T) {
				logs := captureInfo(t)
				fastSpritePassPolls(t)
				ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(test.pass))
				output := filepath.Join(t.TempDir(), "sprite.jpg")
				if err := backend.generator(ffmpeg).generateSprite(context.Background(), "scene.mp4", output, params); err != nil {
					t.Fatalf("sprite = %v", err)
				}
				if _, err := os.Stat(output); err != nil {
					t.Fatal(err)
				}
				if passes, tiles := spriteCalls(t, ffmpeg); passes != 1 || tiles != 40 {
					t.Fatalf("passes %d, tiles %d; want one pass, then every tile", passes, tiles)
				}
				log := logs.String()
				if strings.Count(log, "a single-pass sprite fell back to grabbing each tile") != 1 ||
					!strings.Contains(log, test.reason) || !strings.Contains(log, fmt.Sprintf("tiles_written=%d", test.written)) ||
					!strings.Contains(log, "tiles=40") {
					t.Fatalf("fallback log = %s", log)
				}
			})
		}
	}
}

// TestClearSpriteFramesEmptiesTheScratchDirectory: a failed pass's partial
// tiles never reach the per-tile loop's sprite.
func TestClearSpriteFramesEmptiesTheScratchDirectory(t *testing.T) {
	directory := t.TempDir()
	for _, name := range []string{"frame-0000.jpg", "frame-0001.jpg", "frame-%04d.jpg"} {
		if err := os.WriteFile(filepath.Join(directory, name), []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	if err := clearSpriteFrames(directory); err != nil {
		t.Fatal(err)
	}
	if entries, err := os.ReadDir(directory); err != nil || len(entries) != 0 {
		t.Fatalf("left %v, %v", entries, err)
	}
}

// TestASpriteSinglePassNeverRetriesTheGPUTileByTile holds the exceptions to
// the fallback: a GPU error, a stall, a yield to playback, a busy slot, a
// device that paused during the pass and the job's cancellation each end the
// sprite as before (software redoes it, or it stops), with no per-tile
// hardware loop after the pass.
func TestASpriteSinglePassNeverRetriesTheGPUTileByTile(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	fastSpritePassPolls(t)
	params := GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 1_000, Columns: 4, Rows: 4, DurationMS: 16_000}
	ctxFor := func() context.Context {
		return hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	}
	run := func(t *testing.T, generator ffmpegGenerator, ctx context.Context) error {
		t.Helper()
		done := make(chan error, 1)
		go func() {
			done <- generator.generateSprite(ctx, "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"), params)
		}()
		select {
		case err := <-done:
			return err
		case <-time.After(15 * time.Second):
			t.Fatal("the sprite did not end")
			return nil
		}
	}
	assertNoTileLoop := func(t *testing.T, ffmpeg string, wantPasses int) {
		t.Helper()
		if passes, tiles := spriteCalls(t, ffmpeg); passes > wantPasses || tiles != 0 {
			t.Fatalf("passes %d, tiles %d; want no per-tile loop", passes, tiles)
		}
	}

	t.Run("strong GPU error", func(t *testing.T) {
		captureWarnings(t)
		shared, _ := recordingBreaker(t)
		ffmpeg, _ := fakeFrameFFmpeg(t, gpuResetErrorRule)
		generator := stalledHardwareGenerator(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute})
		generator.source = eightKHEVC
		err := run(t, generator, ctxFor())
		if !errors.Is(err, errHardwareDecodeError) || !errors.Is(err, errHardwareDecodeStalled) {
			t.Fatalf("sprite = %v; want the GPU error software redoes", err)
		}
		shared.Wait()
		if !shared.FileExcluded("blob-8k") {
			t.Fatal("a strong GPU error in the pass did not quarantine the file")
		}
		if calls := argsLog(t, ffmpeg); hardwareCalls(calls) != 1 {
			t.Fatalf("hardware runs %q; want the pass only", calls)
		}
	})

	t.Run("weak GPU error", func(t *testing.T) {
		captureWarnings(t)
		shared, _ := recordingBreaker(t)
		ffmpeg, _ := fakeFrameFFmpeg(t, gpuBadPictureRule)
		generator := stalledHardwareGenerator(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute})
		generator.source = eightKHEVC
		err := run(t, generator, ctxFor())
		if !errors.Is(err, errHardwareDecodeError) {
			t.Fatalf("sprite = %v; want the GPU error software redoes", err)
		}
		shared.Wait()
		if shared.FileExcluded("blob-8k") {
			t.Fatal("a weak GPU error quarantined the file")
		}
		if calls := argsLog(t, ffmpeg); hardwareCalls(calls) != 1 {
			t.Fatalf("hardware runs %q; want the pass only", calls)
		}
	})

	t.Run("stall", func(t *testing.T) {
		captureWarnings(t)
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: 300 * time.Millisecond}
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(2, "0", "exec sleep 30")))
		err := run(t, passableHardware(ffmpeg, breaker), ctxFor())
		if !errors.Is(err, errHardwareDecodeStalled) || errors.Is(err, errDecodePaused) {
			t.Fatalf("sprite = %v; want a stall", err)
		}
		assertNoTileLoop(t, ffmpeg, 1)
	})

	t.Run("yield to playback", func(t *testing.T) {
		captureWarnings(t)
		shared := intelSlotsBreaker()
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(1, "0", "exec sleep 30")))
		generator := stalledHardwareGenerator(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute})
		generator.source = eightKHEVC
		done := make(chan error, 1)
		go func() { done <- run(t, generator, ctxFor()) }()
		deadline := time.Now().Add(5 * time.Second)
		for {
			limits := shared.DecodeSlots().Limits([]string{"/dev/dri/renderD128"})
			if len(limits) == 1 && limits[0].InUse == 1 {
				break
			}
			if time.Now().After(deadline) {
				t.Fatal("the pass never took the slot")
			}
			time.Sleep(10 * time.Millisecond)
		}
		playback, err := shared.DecodeSlots().AcquireInteractive(context.Background(), "/dev/dri/renderD128",
			hardwarestall.DecodeClassHEVCBeyondUHD, 2*hardwarestall.KillGrace)
		if err != nil {
			t.Fatalf("playback = %v", err)
		}
		defer playback()
		err = <-done
		if !errors.Is(err, errDecodeYielded) || !errors.Is(err, errHardwareDecodeStalled) {
			t.Fatalf("sprite = %v; want the yield software redoes", err)
		}
		shared.Wait()
		if shared.FileExcluded("blob-8k") || shared.Open("/dev/dri/renderD128") {
			t.Fatal("a yield blamed the file or the device")
		}
		assertNoTileLoop(t, ffmpeg, 1)
	})

	t.Run("busy slot", func(t *testing.T) {
		captureWarnings(t)
		shared := intelSlotsBreaker()
		hold, err := shared.DecodeSlots().AcquireInteractive(context.Background(), "/dev/dri/renderD128",
			hardwarestall.DecodeClassHEVCBeyondUHD, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer hold()
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule("exit 0"))
		generator := stalledHardwareGenerator(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute,
			slotWait: 50 * time.Millisecond})
		generator.source = eightKHEVC
		err = run(t, generator, ctxFor())
		if !errors.Is(err, errDecodeSlotBusy) || !errors.Is(err, errHardwareDecodeStalled) {
			t.Fatalf("sprite = %v; want the refusal software redoes", err)
		}
		assertNoTileLoop(t, ffmpeg, 0)
	})

	t.Run("device paused during the pass", func(t *testing.T) {
		captureWarnings(t)
		shared := hardwarestall.New(0)
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(1, "0", "exec sleep 30")))
		generator := passableHardware(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute})
		done := make(chan error, 1)
		go func() { done <- run(t, generator, ctxFor()) }()
		deadline := time.Now().Add(5 * time.Second)
		for len(argsLog(t, ffmpeg)) == 0 {
			if time.Now().After(deadline) {
				t.Fatal("the pass never started")
			}
			time.Sleep(10 * time.Millisecond)
		}
		shared.Trip(hardwarestall.Stall{Device: "/dev/dri/renderD128", Reason: "another decode stalled"})
		err := <-done
		if !errors.Is(err, errDecodePaused) || !errors.Is(err, errHardwareDecodeStalled) {
			t.Fatalf("sprite = %v; want the paused device's refusal", err)
		}
		assertNoTileLoop(t, ffmpeg, 1)
	})

	t.Run("cancelled", func(t *testing.T) {
		captureWarnings(t)
		for name, generator := range map[string]func(string) ffmpegGenerator{
			"software": passableSoftware,
			"vaapi": func(ffmpeg string) ffmpegGenerator {
				return passableHardware(ffmpeg, &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: time.Minute})
			},
		} {
			t.Run(name, func(t *testing.T) {
				ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(1, "0", "exec sleep 30")))
				ctx, cancel := context.WithCancel(ctxFor())
				time.AfterFunc(300*time.Millisecond, cancel)
				err := run(t, generator(ffmpeg), ctx)
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("sprite = %v; want the cancellation", err)
				}
				assertNoTileLoop(t, ffmpeg, 1)
			})
		}
	})
}

// TestASpriteSinglePassStallsOnlyWithoutProgress is requirement
// for a whole-file pass under a stall timer: (a) a pass that writes no new
// tile for the stall timeout is a stall, with today's breaker record; (b) a
// pass that keeps writing tiles runs far past the timeout and is not.
func TestASpriteSinglePassStallsOnlyWithoutProgress(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	fastSpritePassPolls(t)
	params := GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 1_000, Columns: 4, Rows: 4, DurationMS: 16_000}

	t.Run("no progress", func(t *testing.T) {
		captureWarnings(t)
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: 300 * time.Millisecond}
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(3, "0.1", "exec sleep 30")))
		generator := stalledHardwareGenerator(ffmpeg, breaker)
		generator.source = eightKHEVC
		started := time.Now()
		err := generator.generateSprite(context.Background(), "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"), params)
		if !errors.Is(err, errHardwareDecodeStalled) || time.Since(started) > 10*time.Second {
			t.Fatalf("sprite = %v after %s; want a stall", err, time.Since(started))
		}
		if code, _ := classifyGenerationFailure(err); code != "hardware_decode_stalled" {
			t.Fatalf("failure = %s", code)
		}
		state := breaker.process().State()
		if len(state.Open) != 1 {
			t.Fatalf("breaker = %+v; want the device paused", state)
		}
		cause := state.Open[0].Cause
		if cause.Trigger != hardwarestall.TriggerStallTimeout || cause.Operation != hardwarestall.OperationSprite ||
			cause.Timeout != 300*time.Millisecond || !strings.Contains(cause.Reason, "made no progress") {
			t.Fatalf("stall cause = %+v", cause)
		}
		if _, tiles := spriteCalls(t, ffmpeg); tiles != 0 {
			t.Fatalf("a stalled pass ran %d tiles on their own", tiles)
		}
	})

	t.Run("steady progress", func(t *testing.T) {
		captureWarnings(t)
		logs := captureInfo(t)
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: time.Second}
		// Keep progress frequent but outlast four watchdog intervals even on a busy host.
		params := params
		params.Rows = 12
		params.DurationMS = 48000
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(48, "0.1", "exit 0")))
		generator := passableHardware(ffmpeg, breaker)
		started := time.Now()
		err := generator.generateSprite(context.Background(), "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"), params)
		if err != nil {
			t.Fatalf("an advancing pass = %v", err)
		}
		if elapsed := time.Since(started); elapsed < 3*breaker.timeout() {
			t.Fatalf("the pass took %s; the test needs it to outlast the stall timeout several times", elapsed)
		}
		if breaker.open("/dev/dri/renderD128") {
			t.Fatal("an advancing pass tripped the breaker")
		}
		if passes, tiles := spriteCalls(t, ffmpeg); passes != 1 || tiles != 0 || strings.Contains(logs.String(), "fell back") {
			t.Fatalf("passes %d, tiles %d, log %s; want the one pass", passes, tiles, logs)
		}
	})
}

// TestProgressRearmsOnlyAProgressWatchedStallTimer is the shared watch on
// its own: progress re-arms the timer, its absence still trips it, and a
// watch without progress keeps its fixed timer.
func TestProgressRearmsOnlyAProgressWatchedStallTimer(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	captureWarnings(t)
	timeout := 200 * time.Millisecond
	watchFor := func(breaker *hardwareDecodeBreaker, progress <-chan struct{}) decodeWatch {
		return decodeWatch{breaker: breaker, device: "/dev/dri/renderD128", backend: string(hwgraph.VAAPI),
			what: "test decode", operation: hardwarestall.OperationSprite, bounded: true, progress: progress}
	}
	sleep := func(seconds string) func(context.Context) *exec.Cmd {
		return func(ctx context.Context) *exec.Cmd { return exec.CommandContext(ctx, "sleep", seconds) }
	}

	t.Run("steady progress beyond the timeout", func(t *testing.T) {
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: timeout}
		progress := make(chan struct{})
		stop := make(chan struct{})
		defer close(stop)
		go func() {
			ticker := time.NewTicker(timeout / 4)
			defer ticker.Stop()
			for {
				select {
				case <-stop:
					return
				case <-ticker.C:
					select {
					case progress <- struct{}{}:
					case <-stop:
						return
					}
				}
			}
		}()
		started := time.Now()
		stalled, err := watchFor(breaker, progress).run(context.Background(), sleep("1"))
		if stalled || err != nil || time.Since(started) < 4*timeout {
			t.Fatalf("stalled %t, %v after %s; want a clean run past the timeout", stalled, err, time.Since(started))
		}
		if breaker.open("/dev/dri/renderD128") {
			t.Fatal("an advancing decode tripped the breaker")
		}
	})

	t.Run("no progress", func(t *testing.T) {
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: timeout}
		started := time.Now()
		stalled, _ := watchFor(breaker, make(chan struct{})).run(context.Background(), sleep("30"))
		if !stalled || time.Since(started) > 5*time.Second {
			t.Fatalf("stalled %t after %s; want a stall at the timeout", stalled, time.Since(started))
		}
		if !breaker.open("/dev/dri/renderD128") {
			t.Fatal("a decode without progress did not trip the breaker")
		}
	})

	t.Run("progress stops", func(t *testing.T) {
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: timeout}
		progress := make(chan struct{})
		stop := make(chan struct{})
		defer close(stop)
		// Timed from the progress the watch actually received, not from
		// sleeps, so a slow scheduler cannot fail the test.
		var mu sync.Mutex
		var sent int
		var last time.Time
		go func() {
			ticker := time.NewTicker(timeout / 4)
			defer ticker.Stop()
			for range 4 {
				select {
				case <-stop:
					return
				case <-ticker.C:
				}
				select {
				case progress <- struct{}{}:
					mu.Lock()
					sent, last = sent+1, time.Now()
					mu.Unlock()
				case <-stop:
					return
				}
			}
		}()
		started := time.Now()
		stalled, _ := watchFor(breaker, progress).run(context.Background(), sleep("30"))
		ended := time.Now()
		mu.Lock()
		defer mu.Unlock()
		if !stalled || sent == 0 || ended.Sub(last) < timeout*9/10 || ended.Sub(started) > 5*time.Second {
			t.Fatalf("stalled %t after %s, %d progress, last %s before the stall; want a stall a timeout after the last progress",
				stalled, ended.Sub(started), sent, ended.Sub(last))
		}
	})

	t.Run("fixed timer without progress", func(t *testing.T) {
		breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: timeout}
		started := time.Now()
		stalled, _ := watchFor(breaker, nil).run(context.Background(), sleep("30"))
		if !stalled || time.Since(started) > 5*time.Second {
			t.Fatalf("stalled %t after %s; want the fixed timer", stalled, time.Since(started))
		}
		if reason := breaker.process().State().Open[0].Cause.Reason; !strings.Contains(reason, "still running after the stall timeout") {
			t.Fatalf("fixed timer reason = %q", reason)
		}
	})
}

// TestFFmpegWritesASpriteInOnePass runs the single pass on real FFmpeg: a
// 20s source with a key frame every 2s makes its sprite in one decode and
// one mux, its last tiles blank, with no fallback.
func TestFFmpegWritesASpriteInOnePass(t *testing.T) {
	ffmpegPath, ffprobePath := realFFmpeg(t)
	logs := captureInfo(t)
	root := t.TempDir()
	input := filepath.Join(root, "source.mp4")
	command := exec.Command(ffmpegPath, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=30",
		"-t", "20", "-c:v", "libx264", "-g", "60", "-pix_fmt", "yuv420p", "-y", input)
	if combined, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create sprite source: %v: %s", err, combined)
	}
	logging, calls := loggingFFmpeg(t, ffmpegPath)
	params := GenerateThumbnailParams{AssetType: string(storage.SeekAssetSprite), Width: 32, Height: 18,
		IntervalMS: 3_000, Columns: 4, Rows: 3, DurationMS: 20_000}
	output := filepath.Join(root, "sprite.jpg")
	// The logging wrapper has no FFprobe beside it: the gate reads the codec
	// with the real one.
	if err := (ffmpegGenerator{path: logging, probePath: ffprobePath}).generateSprite(context.Background(), input, output,
		params); err != nil {
		t.Fatalf("generate sprite: %v", err)
	}
	if err := validateSprite(output, params); err != nil {
		t.Fatalf("validate sprite: %v", err)
	}
	if runs := calls(); len(runs) != 2 || !strings.Contains(runs[0], "select=") || !strings.Contains(runs[0], "fps=fps=1000/3000") || !strings.Contains(runs[1], "tile=4x3") {
		t.Fatalf("runs = %q; want one pass and the mux", runs)
	}
	if strings.Contains(logs.String(), "fell back") {
		t.Fatalf("the real pass fell back: %s", logs)
	}
}

// TestASpriteSinglePassRunsOnTheRealGPU runs the single pass, frames kept on
// the device through fps, on this host's first GPU (VideoToolbox on the
// owner's Mac) under a progress-watched stall timer.
func TestASpriteSinglePassRunsOnTheRealGPU(t *testing.T) {
	generator, ffmpeg := realHardwareGenerator(t)
	logs := captureInfo(t)
	root := t.TempDir()
	input := filepath.Join(root, "source.mp4")
	command := exec.Command(ffmpeg, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=1280x720:rate=30",
		"-t", "20", "-c:v", "libx264", "-g", "60", "-pix_fmt", "yuv420p", "-y", input)
	if combined, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create sprite source: %v: %s", err, combined)
	}
	logging, calls := loggingFFmpeg(t, ffmpeg)
	generator.path = logging
	generator.decode = &hardwareDecodeBreaker{shared: hardwarestall.New(0)}
	params := GenerateThumbnailParams{AssetType: string(storage.SeekAssetSprite), Width: 160, Height: 90,
		IntervalMS: 2_000, Columns: 5, Rows: 2, DurationMS: 20_000}
	output := filepath.Join(root, "sprite.jpg")
	if err := generator.generateSprite(context.Background(), input, output, params); err != nil {
		t.Fatalf("generate sprite on %s: %v", generator.hwaccel, err)
	}
	if err := validateSprite(output, params); err != nil {
		t.Fatal(err)
	}
	runs := calls()
	if len(runs) != 2 || !strings.Contains(runs[0], "-hwaccel "+generator.hwaccel) || !strings.Contains(runs[0], "-vf select=") {
		t.Fatalf("runs = %q; want one GPU pass and the mux", runs)
	}
	if strings.Contains(logs.String(), "fell back") {
		t.Fatalf("the GPU pass fell back: %s", logs)
	}
}

// realFFmpeg is this host's FFmpeg and FFprobe, or skips the test.
func realFFmpeg(t *testing.T) (string, string) {
	t.Helper()
	ffmpegPath, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobePath, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		t.Skip("FFmpeg and FFprobe are not installed")
	}
	return ffmpegPath, ffprobePath
}

// spriteTileDifference is the mean absolute difference of two tiles' pixel
// channels, 0 to 255.
func spriteTileDifference(t *testing.T, first, second string) float64 {
	t.Helper()
	decode := func(path string) image.Image {
		file, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		picture, err := jpeg.Decode(file)
		if err != nil {
			t.Fatalf("decode %s: %v", path, err)
		}
		return picture
	}
	a, b := decode(first), decode(second)
	if a.Bounds() != b.Bounds() {
		t.Fatalf("tile sizes %v and %v differ", a.Bounds(), b.Bounds())
	}
	total, count := 0.0, 0.0
	for y := a.Bounds().Min.Y; y < a.Bounds().Max.Y; y++ {
		for x := a.Bounds().Min.X; x < a.Bounds().Max.X; x++ {
			r1, g1, b1, _ := a.At(x, y).RGBA()
			r2, g2, b2, _ := b.At(x, y).RGBA()
			for _, pair := range [][2]uint32{{r1, r2}, {g1, g2}, {b1, b2}} {
				total += math.Abs(float64(pair[0]>>8) - float64(pair[1]>>8))
				count++
			}
		}
	}
	return total / count
}

// TestFFmpegSpriteSinglePassPicksEachSlotsFirstKeyFrame runs the single pass
// on real FFmpeg over a source with a key frame every second and a 3s
// interval, three key frames per slot: every tile is the per-tile loop's
// grab for its slot (the first key frame at or after it), not a later key
// frame of the slot, which fps alone (round=down keeps a slot's last frame)
// would show. testsrc draws a new picture each frame, so a later key frame
// is plainly different. Every slot starts on a key frame, so a pass that
// mis-times key frames by even a frame (as -discard nokey does in MP4)
// fails too.
func TestFFmpegSpriteSinglePassPicksEachSlotsFirstKeyFrame(t *testing.T) {
	ffmpegPath, ffprobePath := realFFmpeg(t)
	root := t.TempDir()
	input := filepath.Join(root, "source.mp4")
	command := exec.Command(ffmpegPath, "-nostdin", "-v", "error", "-f", "lavfi", "-i", "testsrc=size=320x180:rate=30",
		"-t", "12", "-c:v", "libx264", "-g", "30", "-keyint_min", "30", "-sc_threshold", "0", "-pix_fmt", "yuv420p",
		"-y", input)
	if combined, err := command.CombinedOutput(); err != nil {
		t.Fatalf("create sprite source: %v: %s", err, combined)
	}
	keyFrames, err := exec.Command(ffprobePath, "-v", "error", "-select_streams", "v:0", "-skip_frame", "nokey",
		"-show_entries", "frame=pts_time", "-of", "csv=p=0", input).Output()
	if err != nil || len(strings.Fields(string(keyFrames))) < 12 {
		t.Fatalf("the fixture has key frames %q (%v); want one a second", keyFrames, err)
	}
	params := GenerateThumbnailParams{AssetType: string(storage.SeekAssetSprite), Width: 160, Height: 90,
		IntervalMS: 3_000, Columns: 2, Rows: 2, DurationMS: 12_000}
	generator := ffmpegGenerator{path: ffmpegPath, probePath: ffprobePath}
	passDirectory, loopDirectory := filepath.Join(root, "pass"), filepath.Join(root, "loop")
	for _, directory := range []string{passDirectory, loopDirectory} {
		if err := os.Mkdir(directory, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	pass, err := generator.spriteSinglePass(context.Background(), input, passDirectory, params)
	if err != nil || pass.written != 4 || pass.fallback != "" {
		t.Fatalf("pass = %+v, %v; want every tile", pass, err)
	}
	if err := generator.grabSpriteFrames(context.Background(), input, loopDirectory, params); err != nil {
		t.Fatal(err)
	}
	for index := int64(0); index < 4; index++ {
		tile := spriteFramePath(passDirectory, index)
		if difference := spriteTileDifference(t, tile, spriteFramePath(loopDirectory, index)); difference > 1 {
			t.Fatalf("tile %d differs from the per-tile grab by %.2f", index, difference)
		}
		// The slot's last key frame, the one fps alone keeps, is not it.
		late := filepath.Join(root, fmt.Sprintf("late-%d.jpg", index))
		lateArgs := spriteFrameArgs(generator, input, late, float64(index*3+2), params)
		if combined, err := exec.Command(ffmpegPath, lateArgs...).CombinedOutput(); err != nil {
			t.Fatalf("grab the slot's last key frame: %v: %s", err, combined)
		}
		if difference := spriteTileDifference(t, tile, late); difference < 2 {
			t.Fatalf("tile %d matches its slot's last key frame too (%.2f): the fixture cannot tell them apart", index,
				difference)
		}
	}
}

// TestASpriteSkipsItsSinglePassWhenItCannotBeSafe is the gate decided before
// any decode: an interval over spriteSinglePassMaxIntervalMS,
// whose healthy pass could go the stall timeout without a new tile, and a
// codec that is not a known inter-frame one (or is unknown) make the sprite
// with the per-tile loop directly: no pass starts, nothing stalls, and one
// Info line says why.
func TestASpriteSkipsItsSinglePassWhenItCannotBeSafe(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	fastSpritePassPolls(t)
	// A pass would be healthy but slow: a tile a second, past the 300ms
	// stall timeout, as a long interval on a slow filesystem is.
	slowPass := spritePassRule(writeTiles(4, "1", "exit 0"))
	params := func(interval int64) GenerateThumbnailParams {
		return GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: interval, Columns: 2, Rows: 2,
			DurationMS: 4 * interval}
	}
	for _, test := range []struct {
		name      string
		generator func(t *testing.T, ffmpeg string, breaker *hardwareDecodeBreaker) ffmpegGenerator
		interval  int64
		log       string
	}{
		{"long interval on a GPU", func(_ *testing.T, ffmpeg string, breaker *hardwareDecodeBreaker) ffmpegGenerator {
			return passableHardware(ffmpeg, breaker)
		}, 120_000, "reason=long_interval interval_ms=120000 codec=h264"},
		{"long interval in software", func(_ *testing.T, ffmpeg string, _ *hardwareDecodeBreaker) ffmpegGenerator {
			return passableSoftware(ffmpeg)
		}, 60_001, "reason=long_interval interval_ms=60001 codec=h264"},
		{"intra-only codec on a GPU", func(_ *testing.T, ffmpeg string, breaker *hardwareDecodeBreaker) ffmpegGenerator {
			generator := stalledHardwareGenerator(ffmpeg, breaker)
			generator.source = hwgraph.Source{Codec: "mjpeg"}
			return generator
		}, 10_000, "reason=not_inter_frame_codec interval_ms=10000 codec=mjpeg"},
		{"intra-only codec read by FFprobe", func(t *testing.T, ffmpeg string, _ *hardwareDecodeBreaker) ffmpegGenerator {
			return ffmpegGenerator{path: ffmpeg, probePath: fakeProbe(t, "codec_name=prores\n")}
		}, 10_000, "reason=not_inter_frame_codec interval_ms=10000 codec=prores"},
		{"unknown codec", func(t *testing.T, ffmpeg string, _ *hardwareDecodeBreaker) ffmpegGenerator {
			// FFprobe ran and reported no codec.
			return ffmpegGenerator{path: ffmpeg, probePath: fakeProbe(t, "width=1920\nheight=1080\n")}
		}, 10_000, "reason=unknown_codec interval_ms=10000 codec=\"\""},
		{"codec probe that fails", func(t *testing.T, ffmpeg string, _ *hardwareDecodeBreaker) ffmpegGenerator {
			// The fake's directory has no ffprobe: the probe fails, which
			// says nothing of the codec.
			return ffmpegGenerator{path: ffmpeg}
		}, 10_000, "reason=probe_failed interval_ms=10000 codec=\"\""},
	} {
		t.Run(test.name, func(t *testing.T) {
			captureWarnings(t)
			logs := captureInfo(t)
			breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: 300 * time.Millisecond}
			ffmpeg, _ := fakeFrameFFmpeg(t, slowPass)
			generator := test.generator(t, ffmpeg, breaker)
			if err := generator.generateSprite(context.Background(), "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"),
				params(test.interval)); err != nil {
				t.Fatalf("sprite = %v", err)
			}
			if passes, tiles := spriteCalls(t, ffmpeg); passes != 0 || tiles != 4 {
				t.Fatalf("passes %d, tiles %d; want the per-tile loop only", passes, tiles)
			}
			if breaker.open("/dev/dri/renderD128") || len(breaker.process().State().Open) != 0 {
				t.Fatal("the gated sprite tripped the breaker")
			}
			log := logs.String()
			if strings.Count(log, "a sprite grabs each tile on its own instead of in one pass") != 1 ||
				!strings.Contains(log, test.log) || strings.Contains(log, "fell back") {
				t.Fatalf("log = %s; want one gate line with %s", log, test.log)
			}
		})
	}

	t.Run("the longest interval and a known codec keep the pass", func(t *testing.T) {
		logs := captureInfo(t)
		ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(4, "0", "exit 0")))
		generator := ffmpegGenerator{path: ffmpeg, probePath: fakeProbe(t, "codec_name=hevc\n")}
		if err := generator.generateSprite(context.Background(), "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"),
			params(spriteSinglePassMaxIntervalMS)); err != nil {
			t.Fatal(err)
		}
		if passes, tiles := spriteCalls(t, ffmpeg); passes != 1 || tiles != 0 || strings.Contains(logs.String(), "on its own") {
			t.Fatalf("passes %d, tiles %d, log %s; want the one pass", passes, tiles, logs)
		}
	})
}

// TestASpriteWhoseJobEndsAtItsGateReportsTheJobsEnd: a software sprite's codec
// probe cut short by the job's own end reads no codec. The sprite ends with
// the job's error and does not log the source as an unknown codec.
func TestASpriteWhoseJobEndsAtItsGateReportsTheJobsEnd(t *testing.T) {
	logs := captureInfo(t)
	ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(4, "0", "exit 0")))
	generator := ffmpegGenerator{path: ffmpeg, probePath: fakeProbe(t, "codec_name=h264\n")}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	params := GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: 10_000, Columns: 2, Rows: 2, DurationMS: 40_000}
	err := generator.generateSprite(ctx, "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"), params)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("sprite = %v; want the job's cancellation", err)
	}
	if log := logs.String(); strings.Contains(log, "unknown_codec") || strings.Contains(log, "on its own") {
		t.Fatalf("log = %s; want no gate line for a job that ended", log)
	}
	if passes, tiles := spriteCalls(t, ffmpeg); passes != 0 || tiles != 0 {
		t.Fatalf("passes %d, tiles %d; want no FFmpeg run", passes, tiles)
	}
}

// TestAShortSourcesTruncatedSpritePassFallsBack: a 20s source at a 3s interval has
// 7 slots; a pass that wrote one tile and exited cleanly may have stopped
// early, so the per-tile loop redoes the sprite instead of blanking six
// tiles (the tail allowance is at most a tenth of the source's slots).
func TestAShortSourcesTruncatedSpritePassFallsBack(t *testing.T) {
	logs := captureInfo(t)
	ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(1, "0", "exit 0")))
	params := GenerateThumbnailParams{Width: 32, Height: 18, IntervalMS: 3_000, Columns: 4, Rows: 3, DurationMS: 20_000}
	if err := passableSoftware(ffmpeg).generateSprite(context.Background(), "scene.mp4",
		filepath.Join(t.TempDir(), "sprite.jpg"), params); err != nil {
		t.Fatal(err)
	}
	if passes, tiles := spriteCalls(t, ffmpeg); passes != 1 || tiles != 12 {
		t.Fatalf("passes %d, tiles %d; want the pass, then every tile", passes, tiles)
	}
	if log := logs.String(); !strings.Contains(log, "reason=ended_short") || !strings.Contains(log, "tiles_written=1") {
		t.Fatalf("log = %s", log)
	}
}

// TestASpriteSinglePassStopsWhenItsFileIsQuarantined: a file put on the GPU
// quarantine list while its pass runs (a sibling decode of it stalled)
// stops the pass within a poll, with the refusal software redoes; no
// per-tile hardware loop follows, and the device is not paused.
func TestASpriteSinglePassStopsWhenItsFileIsQuarantined(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	fastSpritePassPolls(t)
	captureWarnings(t)
	shared := hardwarestall.New(0)
	ffmpeg, _ := fakeFrameFFmpeg(t, spritePassRule(writeTiles(1, "0", "exec sleep 30")))
	generator := passableHardware(ffmpeg, &hardwareDecodeBreaker{shared: shared, stallTimeout: time.Minute})
	params := GenerateThumbnailParams{Width: 160, Height: 90, IntervalMS: 1_000, Columns: 4, Rows: 4, DurationMS: 16_000}
	ctx := hardwarestall.WithFile(context.Background(), hardwarestall.File{BlobID: "blob-8k"})
	done := make(chan error, 1)
	go func() {
		done <- generator.generateSprite(ctx, "scene.mp4", filepath.Join(t.TempDir(), "sprite.jpg"), params)
	}()
	deadline := time.Now().Add(5 * time.Second)
	for len(argsLog(t, ffmpeg)) == 0 {
		if time.Now().After(deadline) {
			t.Fatal("the pass never started")
		}
		time.Sleep(10 * time.Millisecond)
	}
	shared.Trip(hardwarestall.Stall{Device: "/dev/dri/renderD128", Trigger: hardwarestall.TriggerHardwareDecodeError,
		Operation: hardwarestall.OperationPreview, Reason: "a sibling decode failed: Failed to sync surface",
		File: hardwarestall.File{BlobID: "blob-8k"}})
	if !shared.FileExcluded("blob-8k") || shared.Open("/dev/dri/renderD128") {
		t.Fatal("the trip did not quarantine only the file")
	}
	var err error
	select {
	case err = <-done:
	case <-time.After(15 * time.Second):
		t.Fatal("the pass did not stop")
	}
	if !errors.Is(err, errFileGPUQuarantined) || !errors.Is(err, errHardwareDecodeStalled) {
		t.Fatalf("sprite = %v; want the quarantine's refusal", err)
	}
	if passes, tiles := spriteCalls(t, ffmpeg); passes != 1 || tiles != 0 {
		t.Fatalf("passes %d, tiles %d; want no per-tile loop", passes, tiles)
	}
	if shared.Open("/dev/dri/renderD128") {
		t.Fatal("the refusal paused the device")
	}
}

// TestProgressAsTheStallTimerFiresReArmsIt forces the race between a stall
// timer firing and progress arriving: the timer has fired (Stop can no
// longer catch it) and its callback has not yet taken the run's lock when
// progress is handled. The callback must see that progress and re-arm for
// the rest of a timeout instead of tripping; only the re-armed timer, with
// no progress after it, stalls the decode.
func TestProgressAsTheStallTimerFiresReArmsIt(t *testing.T) {
	shortKillGrace(t, 200*time.Millisecond)
	captureWarnings(t)
	fired := make(chan struct{})
	release := make(chan struct{})
	firings := 0
	var firingsMu sync.Mutex
	breaker := &hardwareDecodeBreaker{shared: hardwarestall.New(0), stallTimeout: 500 * time.Millisecond}
	breaker.stallTimerFired = func() {
		firingsMu.Lock()
		firings++
		first := firings == 1
		firingsMu.Unlock()
		if first {
			fired <- struct{}{}
			<-release
		}
	}
	progress := make(chan struct{})
	watch := decodeWatch{breaker: breaker, device: "/dev/dri/renderD128", backend: string(hwgraph.VAAPI),
		what: "test decode", operation: hardwarestall.OperationSprite, bounded: true, progress: progress}
	type outcome struct {
		stalled bool
		err     error
	}
	done := make(chan outcome, 1)
	go func() {
		stalled, err := watch.run(context.Background(), func(ctx context.Context) *exec.Cmd {
			return exec.CommandContext(ctx, "sleep", "30")
		})
		done <- outcome{stalled, err}
	}()
	select {
	case <-fired:
	case <-time.After(5 * time.Second):
		t.Fatal("the stall timer never fired")
	}
	// The channel is unbuffered and rearmOnProgress handles one receive at a
	// time, lock and all, so the second send returns only once the first
	// progress has been counted under the run's lock.
	progress <- struct{}{}
	progress <- struct{}{}
	if breaker.open("/dev/dri/renderD128") {
		t.Fatal("the breaker tripped before the fired callback ran")
	}
	close(release)
	var result outcome
	select {
	case result = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("the decode never ended")
	}
	firingsMu.Lock()
	defer firingsMu.Unlock()
	if !result.stalled || firings != 2 {
		t.Fatalf("stalled %t after %d firings; want the fired callback to re-arm, and the re-armed timer to stall",
			result.stalled, firings)
	}
	if reason := breaker.process().State().Open[0].Cause.Reason; !strings.Contains(reason, "made no progress") {
		t.Fatalf("stall reason = %q", reason)
	}
}
