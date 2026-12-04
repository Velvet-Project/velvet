package playback

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// dolbyVisionFiles is the store for plan-time and background profile reads.
type dolbyVisionFiles struct {
	root       string
	storeDelay time.Duration

	mu      sync.Mutex
	stored  map[string]storage.DolbyVisionConfiguration
	targets []storage.DolbyVisionProbeTarget
	writes  chan string
}

func newDolbyVisionFiles(root string) *dolbyVisionFiles {
	return &dolbyVisionFiles{root: root, writes: make(chan string, 16)}
}

func (files *dolbyVisionFiles) ResolveRenditionOriginal(_ context.Context, _,
	renditionID string) (storage.OriginalMediaLocation, error) {
	original := storage.OriginalMediaLocation{SourceRoot: files.root, RelativePath: renditionID + ".mp4",
		BlobID: "blob-" + renditionID}
	// The size and time the file was inspected with.
	if info, err := os.Stat(filepath.Join(files.root, renditionID+".mp4")); err == nil {
		original.SizeBytes, original.ModifiedAt = info.Size(), info.ModTime()
	}
	return original, nil
}

func (files *dolbyVisionFiles) SetInspectionDolbyVision(_ context.Context, blobID string,
	configuration storage.DolbyVisionConfiguration) error {
	time.Sleep(files.storeDelay)
	files.mu.Lock()
	if files.stored == nil {
		files.stored = map[string]storage.DolbyVisionConfiguration{}
	}
	files.stored[blobID] = configuration
	remaining := files.targets[:0]
	for _, target := range files.targets {
		if target.BlobID != blobID {
			remaining = append(remaining, target)
		}
	}
	files.targets = remaining
	files.mu.Unlock()
	files.writes <- blobID
	return nil
}

func (files *dolbyVisionFiles) ListUnprobedDolbyVision(_ context.Context, after string,
	limit int) ([]storage.DolbyVisionProbeTarget, error) {
	files.mu.Lock()
	defer files.mu.Unlock()
	listed := make([]storage.DolbyVisionProbeTarget, 0, limit)
	for _, target := range files.targets {
		if target.BlobID > after && len(listed) < limit {
			listed = append(listed, target)
		}
	}
	return listed, nil
}

func (files *dolbyVisionFiles) storedProfile(t *testing.T, blobID string, wait time.Duration) (int64, bool) {
	t.Helper()
	select {
	case <-files.writes:
	case <-time.After(wait):
	}
	files.mu.Lock()
	defer files.mu.Unlock()
	configuration, ok := files.stored[blobID]
	return configuration.Profile, ok
}

func unprobedDolbyVision(t *testing.T, root, id string) storage.Rendition {
	t.Helper()
	if err := os.WriteFile(filepath.Join(root, id+".mp4"), []byte("media"), 0o600); err != nil {
		t.Fatal(err)
	}
	return storage.Rendition{ID: id, BlobID: "blob-" + id, Container: "mov,mp4,m4a,3gp,3g2,mj2", VideoCodec: "hevc",
		AudioCodec: "aac", Width: 3840, Height: 2160, Bitrate: 20_000_000, DurationMS: 60_000, FrameRate: "24/1",
		VideoProfile: "Main 10", VideoLevel: "153", BitDepth: 10, HDRFormat: "dolby_vision",
		DolbyVisionProfile: storage.DolbyVisionUnprobed, DolbyVisionLevel: -1, DolbyVisionCompatibility: -1,
		Colour: storage.VideoColour{Transfer: "smpte2084"}}
}

func flatPresentation() storage.Presentation {
	return storage.Presentation{ID: "presentation", Kind: "flat", Projection: "rectilinear", StereoLayout: "mono"}
}

func dolbyVisionRequest() Request {
	capabilities := webCapabilities(3840, 2160, "hevc", "h264")
	capabilities.HDRFormats = []string{"dolby_vision", "hdr10"}
	return Request{ClientXRMode: "theater", Capabilities: capabilities}
}

// A Dolby Vision row inspected before profiles were stored (-1) is read at
// plan time: profile 7 plays its base layer, profile 8 is copied, and a
// failed read tone-maps this play without storing anything.
func TestPlanTimeDolbyVisionReadDecidesTheCopy(t *testing.T) {
	for _, test := range []struct {
		name     string
		profile  int64
		probeErr error
		toneMap  bool
		stored   bool
		strip    bool
	}{
		{"profile 7 plays its base layer", 7, nil, false, true, true},
		{"profile 8 is copied", 8, nil, false, true, false},
		{"a failed read is tone-mapped", 0, errors.New("timed out"), true, false, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			files := newDolbyVisionFiles(t.TempDir())
			catalog := &directPlayCatalog{presentation: flatPresentation(),
				renditions: []storage.Rendition{unprobedDolbyVision(t, files.root, "dv")}}
			service := newDirectPlayService(catalog)
			probes := 0
			service.SetDolbyVisionProbe(files, func(_ context.Context, file *os.File) (storage.DolbyVisionConfiguration, error) {
				probes++
				if filepath.Base(file.Name()) != "dv.mp4" {
					t.Errorf("probed %s", file.Name())
				}
				return storage.DolbyVisionConfiguration{Profile: test.profile, Level: 6, Compatibility: 1}, test.probeErr
			})
			plan, err := service.Resolve(context.Background(), "scene", dolbyVisionRequest())
			if err != nil || probes != 1 {
				t.Fatalf("plan err=%v probes=%d", err, probes)
			}
			if plan.Streams.ToneMapHDR != test.toneMap || plan.Streams.StripDolbyVision != test.strip ||
				(test.toneMap == (plan.Intent == IntentDirect || plan.Intent == IntentRemux)) {
				t.Fatalf("intent %s tone-map %t strip %t, want tone-map %t strip %t (%v)", plan.Intent,
					plan.Streams.ToneMapHDR, plan.Streams.StripDolbyVision, test.toneMap, test.strip, plan.ReasonCodes)
			}
			wait := 2 * time.Second
			if !test.stored {
				wait = 100 * time.Millisecond
			}
			if profile, stored := files.storedProfile(t, "blob-dv", wait); stored != test.stored ||
				(test.stored && profile != test.profile) {
				t.Fatalf("stored profile %d (stored=%t), want stored=%t", profile, stored, test.stored)
			}
		})
	}
}

// Only the plan's candidates are read: an unrelated Dolby Vision rendition
// never delays a play of another one.
func TestPlanTimeDolbyVisionReadsOnlyTheCandidates(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	sdr := unprobedDolbyVision(t, files.root, "sdr")
	sdr.HDRFormat, sdr.BitDepth, sdr.VideoProfile = "", 8, "Main"
	// A Dolby Vision rendition this client can neither decode nor have
	// converted is no candidate.
	unplayable := unprobedDolbyVision(t, files.root, "dv")
	unplayable.VideoCodec = "av1"
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{sdr, unplayable}}
	service := newDirectPlayService(catalog)
	service.SetDolbyVisionProbe(files, func(_ context.Context, file *os.File) (storage.DolbyVisionConfiguration, error) {
		t.Errorf("an unrelated rendition was read: %s", file.Name())
		return storage.DolbyVisionConfiguration{}, errors.New("unexpected")
	})
	request := dolbyVisionRequest()
	request.Capabilities.AllowTranscode = false
	if plan, err := service.Resolve(context.Background(), "scene", request); err != nil || plan.Intent != IntentDirect {
		t.Fatalf("plan %s err=%v", plan.Intent, err)
	}
}

// The whole read is bounded (3 s, however many candidates) and the plan
// never waits for the profile to be stored.
func TestPlanTimeDolbyVisionReadIsBoundedAndNeverWaitsForTheStore(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	catalog := &directPlayCatalog{presentation: flatPresentation(), renditions: []storage.Rendition{
		unprobedDolbyVision(t, files.root, "dv-a"), unprobedDolbyVision(t, files.root, "dv-b")}}
	service := newDirectPlayService(catalog)
	service.SetDolbyVisionProbe(files, func(ctx context.Context, _ *os.File) (storage.DolbyVisionConfiguration, error) {
		<-ctx.Done()
		return storage.DolbyVisionConfiguration{}, ctx.Err()
	})
	started := time.Now()
	plan, err := service.Resolve(context.Background(), "scene", dolbyVisionRequest())
	if elapsed := time.Since(started); err != nil || elapsed > planTimeDolbyVisionBudget+time.Second ||
		!plan.Streams.ToneMapHDR {
		t.Fatalf("hung reads took %s (tone-map %t, err=%v), want one bounded wait", elapsed, plan.Streams.ToneMapHDR, err)
	}

	files.storeDelay = 3 * time.Second
	service.SetDolbyVisionProbe(files, func(context.Context, *os.File) (storage.DolbyVisionConfiguration, error) {
		return storage.DolbyVisionConfiguration{Profile: 8, Level: 6, Compatibility: 1}, nil
	})
	started = time.Now()
	plan, err = service.Resolve(context.Background(), "scene", dolbyVisionRequest())
	if elapsed := time.Since(started); err != nil || elapsed > time.Second || plan.Intent != IntentDirect {
		t.Fatalf("the plan waited %s for the store (intent %s, err=%v)", elapsed, plan.Intent, err)
	}
}

// The read is made only when the profile matters: not for a client that plays every profile, but for one needing a base layer.
func TestPlanTimeDolbyVisionReadOnlyWhenTheProfileMatters(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	catalog := &directPlayCatalog{presentation: flatPresentation(),
		renditions: []storage.Rendition{unprobedDolbyVision(t, files.root, "dv")}}
	reads := 0
	for _, test := range []struct {
		formats []string
		reads   int
	}{
		{[]string{"dolby_vision", "dolby_vision_5", "dolby_vision_7", "dolby_vision_8", "dolby_vision_10"}, 0},
		{[]string{"dolby_vision", "dolby_vision_7"}, 1},
		{[]string{"hdr10"}, 1},
	} {
		reads = 0
		// A fresh service per case: a read profile is remembered in-process.
		service := newDirectPlayService(catalog)
		service.SetDolbyVisionProbe(files, func(context.Context, *os.File) (storage.DolbyVisionConfiguration, error) {
			reads++
			return storage.DolbyVisionConfiguration{Profile: 8, Level: 6, Compatibility: 1}, nil
		})
		capabilities := webCapabilities(3840, 2160, "hevc", "h264")
		capabilities.HDRFormats = test.formats
		if _, err := service.Resolve(context.Background(), "scene", Request{ClientXRMode: "theater",
			Capabilities: capabilities}); err != nil {
			t.Fatal(err)
		}
		if reads != test.reads {
			t.Fatalf("formats %v: %d reads, want %d", test.formats, reads, test.reads)
		}
	}
}

// openFile opens a file a probe reads (any content: the fake FFprobe
// ignores it).
func openFile(t *testing.T, name string) *os.File {
	t.Helper()
	path := filepath.Join(t.TempDir(), name)
	if _, err := os.Stat(path); err != nil {
		if err := os.WriteFile(path, []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file
}

func fakeFFprobe(t *testing.T, body string) string {
	t.Helper()
	script := filepath.Join(t.TempDir(), "ffprobe")
	if err := os.WriteFile(script, []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return script
}

func TestFFprobeDolbyVisionReadsTheRecordAndNamesFinalFailures(t *testing.T) {
	payload := `{"streams":[{"index":0,"side_data_list":[{"side_data_type":"DOVI configuration record",` +
		`"dv_profile":8,"dv_level":6,"dv_bl_signal_compatibility_id":1}]}]}`
	configuration, err := FFprobeDolbyVision(fakeFFprobe(t, "printf '%s' '"+payload+"'"))(context.Background(), openFile(t, "dv.mp4"))
	if err != nil || configuration != (storage.DolbyVisionConfiguration{Profile: 8, Level: 6, Compatibility: 1}) {
		t.Fatalf("configuration %#v err=%v", configuration, err)
	}
	// A file FFprobe cannot decode will not decode later either.
	_, err = FFprobeDolbyVision(fakeFFprobe(t, "echo 'dv.mp4: Invalid data found when processing input' >&2; exit 1"))(
		context.Background(), openFile(t, "dv.mp4"))
	if err == nil || !finalDolbyVisionFailure(err) {
		t.Fatalf("an undecodable file is not a final failure: %v", err)
	}
	// An I/O failure or a timeout may pass.
	_, err = FFprobeDolbyVision(fakeFFprobe(t, "echo 'dv.mp4: Input/output error' >&2; exit 1"))(
		context.Background(), openFile(t, "dv.mp4"))
	if err == nil || finalDolbyVisionFailure(err) {
		t.Fatalf("an I/O error is final: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err = FFprobeDolbyVision(fakeFFprobe(t, "exec sleep 5"))(ctx, openFile(t, "dv.mp4"))
	if err == nil || finalDolbyVisionFailure(err) {
		t.Fatalf("a timed-out read is final: %v", err)
	}

	ffmpeg, ffmpegErr := exec.LookPath("ffmpeg")
	ffprobe, ffprobeErr := exec.LookPath("ffprobe")
	if ffmpegErr != nil || ffprobeErr != nil {
		t.Skip("ffmpeg unavailable")
	}
	plain := filepath.Join(t.TempDir(), "plain.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=12",
		"-t", "1", "-c:v", "libx264", "-pix_fmt", "yuv420p", plain).CombinedOutput(); err != nil {
		t.Fatalf("encode: %v %s", err, output)
	}
	opened, err := os.Open(plain)
	if err != nil {
		t.Fatal(err)
	}
	defer opened.Close()
	// Read through the open file, as /dev/fd/3.
	if _, err := FFprobeDolbyVision(ffprobe)(context.Background(), opened); !errors.Is(err, ErrNoDolbyVisionRecord) {
		t.Fatalf("a file without a configuration record: %v", err)
	}
}

func backfillTargets(t *testing.T, files *dolbyVisionFiles, names ...string) {
	t.Helper()
	for _, name := range names {
		if err := os.WriteFile(filepath.Join(files.root, name+".mp4"), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
		files.targets = append(files.targets, storage.DolbyVisionProbeTarget{BlobID: "blob-" + name,
			SourceRoot: files.root, RelativePath: name + ".mp4"})
	}
}

func permitAlways(context.Context) (func(), error) { return func() {}, nil }

// The background read stores what it reads, marks a file with no record or
// that cannot be decoded, and leaves a file whose read may pass (a timeout)
// unprobed, backing it off rather than retrying it at once.
func TestDolbyVisionBackfillSettlesFinalAnswersAndBacksOffTransientOnes(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	backfillTargets(t, files, "eight", "none", "slow", "unreadable")
	reads := map[string]int{}
	probe := func(_ context.Context, file *os.File) (storage.DolbyVisionConfiguration, error) {
		name := filepath.Base(file.Name())
		reads[name]++
		switch name {
		case "eight.mp4":
			return storage.DolbyVisionConfiguration{Profile: 8, Level: 6, Compatibility: 1}, nil
		case "none.mp4":
			return storage.DolbyVisionConfiguration{}, ErrNoDolbyVisionRecord
		case "unreadable.mp4":
			return storage.DolbyVisionConfiguration{}, &unreadableDolbyVisionError{err: errors.New("invalid data")}
		}
		return storage.DolbyVisionConfiguration{}, context.DeadlineExceeded
	}
	now := time.Now()
	backfill := NewDolbyVisionBackfill(files, probe, permitAlways)
	backfill.now = func() time.Time { return now }
	settled, err := backfill.Run(context.Background())
	if err != nil || settled != 3 || files.stored["blob-eight"].Profile != 8 ||
		files.stored["blob-none"].Profile != storage.DolbyVisionProbeFailed ||
		files.stored["blob-unreadable"].Profile != storage.DolbyVisionProbeFailed {
		t.Fatalf("settled=%d stored=%#v err=%v", settled, files.stored, err)
	}
	if _, stored := files.stored["blob-slow"]; stored || len(files.targets) != 1 {
		t.Fatalf("a timed-out read was stored as final: %#v", files.stored)
	}
	// Backed off: the next pass does not read it again yet; later it does.
	if _, err := backfill.Run(context.Background()); err != nil || reads["slow.mp4"] != 1 {
		t.Fatalf("a backed-off file was read again at once: %d reads, err=%v", reads["slow.mp4"], err)
	}
	now = now.Add(dolbyVisionRetryFirst)
	if _, err := backfill.Run(context.Background()); err != nil || reads["slow.mp4"] != 2 {
		t.Fatalf("a backed-off file was never retried: %d reads, err=%v", reads["slow.mp4"], err)
	}
}

// Memory, I/O or CPU pressure (the resource admission) holds the background
// read: nothing is read while it withholds admission.
func TestDolbyVisionBackfillWaitsForTheResourceAdmission(t *testing.T) {
	files := newDolbyVisionFiles(t.TempDir())
	backfillTargets(t, files, "eight")
	probe := func(context.Context, *os.File) (storage.DolbyVisionConfiguration, error) {
		t.Error("a file was read under resource pressure")
		return storage.DolbyVisionConfiguration{Profile: 8}, nil
	}
	underPressure := func(ctx context.Context) bool { <-ctx.Done(); return false }
	permits := 0
	gate := DolbyVisionBackfillGate(underPressure, func(context.Context) (func(), error) {
		permits++
		return func() {}, nil
	})
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	if settled, err := NewDolbyVisionBackfill(files, probe, gate).Run(ctx); !errors.Is(err, context.DeadlineExceeded) ||
		settled != 0 || permits != 0 || len(files.stored) != 0 {
		t.Fatalf("settled=%d permits=%d err=%v under pressure", settled, permits, err)
	}
	admitted := DolbyVisionBackfillGate(func(context.Context) bool { return true }, permitAlways)
	reads := 0
	if settled, err := NewDolbyVisionBackfill(files, func(context.Context, *os.File) (storage.DolbyVisionConfiguration, error) {
		reads++
		return storage.DolbyVisionConfiguration{Profile: 8}, nil
	}, admitted).Run(context.Background()); err != nil || settled != 1 || reads != 1 {
		t.Fatalf("admitted backfill settled=%d reads=%d err=%v", settled, reads, err)
	}
}

// FFprobe reads the open file it is given (descriptor 3), never its path:
// a file renamed over the path after the open is not what is read.
func TestFFprobeDolbyVisionReadsTheOpenFileNotItsPath(t *testing.T) {
	record := func(profile int) string {
		return `{"streams":[{"index":0,"side_data_list":[{"side_data_type":"DOVI configuration record",` +
			`"dv_profile":` + fmt.Sprint(profile) + `,"dv_level":6,"dv_bl_signal_compatibility_id":1}]}]}`
	}
	ffprobe := fakeFFprobe(t, "for last; do :; done\ncase \"$(cat \"$last\")\" in inspected) printf '%s' '"+
		record(8)+"';; *) printf '%s' '"+record(7)+"';; esac")
	root := t.TempDir()
	path := filepath.Join(root, "dv.mp4")
	if err := os.WriteFile(path, []byte("inspected"), 0o600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := os.WriteFile(path+".new", []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(path+".new", path); err != nil {
		t.Fatal(err)
	}
	configuration, err := FFprobeDolbyVision(ffprobe)(context.Background(), file)
	if err != nil || configuration.Profile != 8 {
		t.Fatalf("read profile %d (err=%v), want the open file's 8, not the replacement's", configuration.Profile, err)
	}
}
