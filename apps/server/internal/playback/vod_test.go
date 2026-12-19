package playback

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func TestVODLayoutListsTheWholeDuration(t *testing.T) {
	for _, test := range []struct {
		durationMS int64
		count      int
		last       int64
	}{
		{30_000, 15, 2_000}, {30_400, 15, 2_400}, {30_600, 16, 600}, {300, 1, 300}, {0, 0, 0},
		{vodMaxSegments*segmentMS + 1_000, 0, 0},
	} {
		layout := vodLayout(test.durationMS)
		if len(layout) != test.count || test.count > 0 && layout[len(layout)-1] != test.last {
			t.Fatalf("vodLayout(%d) = %d segments, last %v", test.durationMS, len(layout), layout)
		}
		sum := int64(0)
		for _, length := range layout {
			sum += length
		}
		if test.count > 0 && sum != test.durationMS {
			t.Fatalf("vodLayout(%d) covers %d ms", test.durationMS, sum)
		}
	}
}

func TestVODTranscodeGrid(t *testing.T) {
	for _, tc := range []struct {
		name, executor string
		remote         RemoteRunner
		duration, step int64
	}{
		{"local", "software", nil, 60000, 1000},
		{"quick sync", "qsv", nil, 60000, 1000},
		{"remote quick sync", "qsv", &fakeRemoteRunner{}, 60000, 2000},
		{"hardware", "vaapi", nil, 60000, 2000},
		{"worker", "software", &fakeRemoteRunner{}, 60000, 2000},
		{"long film", "software", nil, 10800000, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &DeliveryService{config: DeliveryConfig{VOD: true, Remote: tc.remote}}
			body, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
				Audio: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"}, SourceHeight: 1920, ExpectedDurationMS: tc.duration})
			plan, ok := service.vodPlanFor(context.Background(), storage.PlaybackSession{Executor: tc.executor, StreamPlanJSON: string(body)}, "/media/a.mp4")
			if !ok || len(plan.starts) < 2 || plan.starts[1] != tc.step {
				t.Fatalf("expected a %d ms grid", tc.step)
			}
		})
	}
}

func TestPortraitStartupGrid(t *testing.T) {
	for _, tc := range []struct {
		name          string
		width, height int64
		remote        RemoteRunner
		step          int64
	}{
		{"portrait", 1214, 2160, nil, 1000},
		{"landscape", 2160, 1214, nil, 2000},
		{"4k", 3840, 2160, nil, 1000},
		{"small", 720, 1280, nil, 2000},
		{"unknown", 0, 2160, nil, 2000},
		{"remote", 1214, 2160, &fakeRemoteRunner{}, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &DeliveryService{config: DeliveryConfig{VOD: true, Remote: tc.remote}}
			streams := transcode.Plan{
				Video:         transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "hevc"},
				Audio:         transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
				ExpectedWidth: tc.width, ExpectedHeight: tc.height, ExpectedDurationMS: 1216117,
			}
			body, _ := json.Marshal(streams)
			step := service.transcodeStep(streams, "vaapi", false)
			session := storage.PlaybackSession{Executor: "vaapi", StreamPlanJSON: string(body),
				StartPositionMS: playbackStartPosition(161750, streams, streams.ExpectedDurationMS, step)}
			plan, ok := service.vodPlanFor(context.Background(), session, "/media/clip.mp4")
			if !ok || len(plan.starts) < 2 || plan.starts[1] != tc.step || session.StartPositionMS != 161750/tc.step*tc.step {
				t.Fatalf("wrong grid or resume: step %d start %d", step, session.StartPositionMS)
			}
			runner := newVODRunner("", session, plan, nil)
			if plan.starts[runner.first] != session.StartPositionMS || int64(runner.window(3))*tc.step != 6000 {
				t.Fatal("resume or buffer window changed relative to playlist")
			}
		})
	}
}

func TestVAAPIVRStartupGrid(t *testing.T) {
	for _, tc := range []struct {
		name                  string
		remote                RemoteRunner
		view                  ViewMode
		width, duration, step int64
	}{
		{"local VR", nil, ViewModeViewport2D, 3840, 380300, 1000},
		{"remote VR", &fakeRemoteRunner{}, ViewModeViewport2D, 3840, 380300, 2000},
		{"flat conversion", nil, ViewModeDerived2D, 3840, 380300, 2000},
		{"small VR", nil, ViewModeViewport2D, 1280, 380300, 2000},
		{"long VR", nil, ViewModeViewport2D, 3840, 10800000, 2000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			service := &DeliveryService{config: DeliveryConfig{VOD: true, Remote: tc.remote}}
			body, _ := json.Marshal(transcode.Plan{
				Video:       transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "hevc"},
				Audio:       transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
				SourceWidth: tc.width, ExpectedDurationMS: tc.duration,
			})
			session := storage.PlaybackSession{
				Executor: "vaapi", Projection: "equirectangular_180", StereoLayout: "side_by_side",
				ViewMode: string(tc.view), StartPositionMS: 77000, StreamPlanJSON: string(body),
			}
			plan, ok := service.vodPlanFor(context.Background(), session, "/media/vr.mp4")
			if !ok || len(plan.starts) < 2 || plan.starts[1] != tc.step {
				t.Fatalf("expected a %d ms grid", tc.step)
			}
			runner := newVODRunner("", session, plan, nil)
			if start := plan.starts[runner.first]; start != session.StartPositionMS/tc.step*tc.step {
				t.Fatalf("wrong resume boundary %d", start)
			}
		})
	}
}

func TestVODEligibility(t *testing.T) {
	plan := func(audio transcode.Action) string {
		body, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
			Audio: transcode.Stream{Action: audio, OutputCodec: "aac"}, ExpectedDurationMS: 60_000})
		return string(body)
	}
	service := &DeliveryService{config: DeliveryConfig{VOD: true}}
	session := storage.PlaybackSession{StreamPlanJSON: plan(transcode.ActionTranscode)}
	if !service.vodEligible(session, "/media/a.mkv") {
		t.Fatal("a transcode with converted audio was not on demand")
	}
	for name, test := range map[string]struct {
		session storage.PlaybackSession
		input   string
		enabled bool
	}{
		"flag off":     {session, "/media/a.mp4", false},
		"copied audio": {storage.PlaybackSession{StreamPlanJSON: plan(transcode.ActionCopy)}, "/media/a.mp4", true},
		"download": {storage.PlaybackSession{StreamPlanJSON: plan(transcode.ActionTranscode),
			Purpose: storage.PlaybackPurposeDownload}, "/media/a.mp4", true},
		"unindexed container": {session, "/media/a.TS", true},
	} {
		service.config.VOD = test.enabled
		if service.vodEligible(test.session, test.input) {
			t.Fatalf("%s: delivered on demand", name)
		}
	}
}

// TestVODPlansConvertCopiedAudioFromTheStart: with on-demand delivery a
// transcode from 0 converts copied audio as a later start would, so any
// segment can start a run; without AAC it keeps copying (and EVENT).
func TestVODPlansConvertCopiedAudioFromTheStart(t *testing.T) {
	stereo := []storage.AudioStream{{Codec: "ac3", Channels: 2, ChannelLayout: "stereo"}}
	vod := func(service *Service) { service.SetVOD(true) }
	plan, stored := resolveOffsetAudio(t, "ac3", []string{"ac3", "aac"}, stereo, true, 0, vod)
	if stored.Audio.Action != transcode.ActionTranscode || stored.Audio.OutputCodec != "aac" ||
		plan.Streams.Audio.Action != transcode.ActionTranscode || plan.StartPositionMS != 0 {
		t.Fatalf("an on-demand session from 0 kept %+v", stored.Audio)
	}
	if _, stored = resolveOffsetAudio(t, "ac3", []string{"ac3"}, stereo, true, 0, vod); stored.Audio.Action != transcode.ActionCopy {
		t.Fatalf("a client without AAC got %+v", stored.Audio)
	}
	if _, stored = resolveOffsetAudio(t, "ac3", []string{"ac3", "aac"}, stereo, true, 0); stored.Audio.Action != transcode.ActionCopy {
		t.Fatalf("without on-demand delivery a session from 0 got %+v", stored.Audio)
	}
}

// vodTestRunner is a runner with a 20-segment layout, a viewer per session
// and a run at start..next.
func vodTestRunner(t *testing.T, start, next int, sessions ...string) (*vodRunner, map[string][]string) {
	t.Helper()
	plan, _ := json.Marshal(transcode.Plan{Video: transcode.Stream{Action: transcode.ActionTranscode},
		ExpectedDurationMS: 40_000})
	vod := newVODRunner(t.TempDir(), storage.PlaybackSession{StreamPlanJSON: string(plan)}, vodGridPlan(40_000), nil)
	ids := map[string][]string{}
	for _, session := range sessions {
		names := map[string]namedPlaybackResource{}
		for index := range vod.layout {
			id := fmt.Sprintf("%s-%d", session, index)
			names[vodSegmentName(index)] = namedPlaybackResource{id: id}
			ids[session] = append(ids[session], id)
		}
		vod.viewer(session, names)
	}
	vod.beginRun(start, "run")
	vod.run.next = next
	for index := start; index < next; index++ {
		vod.produced[index] = true
	}
	return vod, ids
}

func TestVODRequestsWaitNearAndRestartFar(t *testing.T) {
	now := time.Now()
	vod, _ := vodTestRunner(t, 0, 3, "a")
	vod.markPublished("a", []int{0, 1})
	if ready, _, err := vod.request("a", 1, now); !ready || err != nil {
		t.Fatalf("a published segment was not ready: %v", err)
	}
	if ready, changed, err := vod.request("a", 2, now); ready || changed == nil || err != nil {
		t.Fatalf("a produced, unpublished segment did not wait: %v", err)
	}
	if _, _, err := vod.request("a", 3+vodFarSegments, now); err != nil || vod.shouldStop() {
		t.Fatalf("a near segment restarted the encoder: %v", err)
	}
	if _, _, err := vod.request("a", 15, now); err != nil || !vod.shouldStop() {
		t.Fatalf("a far segment did not restart the encoder: %v", err)
	}
	if start, ok := vod.nextStart(); !ok || start != 15 {
		t.Fatalf("restart at %d %v, want 15", start, ok)
	}
	// Behind the run is far too.
	vod.beginRun(15, "run-2")
	if _, _, err := vod.request("a", 5, now); err != nil || !vod.shouldStop() {
		t.Fatalf("a segment behind the run did not restart the encoder: %v", err)
	}
	vod.end = 18
	if _, _, err := vod.request("a", 19, now); !errors.Is(err, ErrSegmentBeyondEnd) {
		t.Fatalf("a segment past the media end = %v", err)
	}
}

func TestVODFarSeekDoesNotTakeAnotherViewersEncode(t *testing.T) {
	now := time.Now()
	vod, _ := vodTestRunner(t, 0, 3, "a", "b")
	if _, _, err := vod.request("a", 3, now); err != nil {
		t.Fatal(err)
	}
	if _, _, err := vod.request("b", 15, now.Add(time.Second)); !errors.Is(err, ErrSegmentBusy) || vod.shouldStop() {
		t.Fatalf("a far seek took another viewer's encode: %v", err)
	}
	// Once the other viewer has been quiet for a while, it may.
	if _, _, err := vod.request("b", 15, now.Add(vodBusyWindow+2*time.Second)); err != nil || !vod.shouldStop() {
		t.Fatalf("a far seek after the other viewer went quiet = %v", err)
	}
	vod.drop("a")
	if _, ok := vod.indexOf("a", "a-1"); ok {
		t.Fatal("a viewer that left still resolves its segments")
	}
}

func TestVODSkipsAheadOfProducedSegmentsAndFillsGaps(t *testing.T) {
	vod, _ := vodTestRunner(t, 0, 0)
	for index := 5; index < 9; index++ {
		vod.produced[index] = true
	}
	vod.run = vodRun{start: 0, next: 5}
	// What collect decides once the run reaches index 5.
	vod.mu.Lock()
	if next, ok := vod.firstMissingLocked(vod.run.next); !ok || next != 9 {
		t.Fatalf("first missing after 5 = %d %v", next, ok)
	}
	vod.mu.Unlock()
	vod.run.next = len(vod.layout)
	for index := 9; index < len(vod.layout); index++ {
		vod.produced[index] = true
	}
	if start, ok := vod.nextStart(); !ok || start != 0 {
		t.Fatalf("gap fill starts at %d %v, want 0", start, ok)
	}
	for index := range 5 {
		vod.produced[index] = true
	}
	if _, ok := vod.nextStart(); ok || !vod.complete() {
		t.Fatal("a complete package asked for another run")
	}
}

func TestVODSegmentWaitIsBounded(t *testing.T) {
	saved := vodSegmentWait
	vodSegmentWait = 200 * time.Millisecond
	defer func() { vodSegmentWait = saved }()
	vod, ids := vodTestRunner(t, 0, 0, "a")
	service := &DeliveryService{}
	service.vodSessions.Store("a", vod)
	started := time.Now()
	if err := service.AwaitSegment(context.Background(), "a", ids["a"][1]); !errors.Is(err, ErrSegmentPending) {
		t.Fatalf("an unproduced segment = %v, want pending", err)
	}
	if waited := time.Since(started); waited < vodSegmentWait || waited > 5*vodSegmentWait {
		t.Fatalf("waited %s", waited)
	}
	if err := service.AwaitSegment(context.Background(), "a", "not-a-segment"); !errors.Is(err, ErrSegmentUnknown) {
		t.Fatalf("an unknown resource = %v", err)
	}
	// Publication wakes a waiter at once.
	go func() {
		time.Sleep(50 * time.Millisecond)
		vod.markPublished("a", []int{1})
	}()
	if err := service.AwaitSegment(context.Background(), "a", ids["a"][1]); err != nil {
		t.Fatalf("a published segment = %v", err)
	}
	// The end of the encode wakes waiters too.
	go func() {
		time.Sleep(50 * time.Millisecond)
		vod.close()
	}()
	if err := service.AwaitSegment(context.Background(), "a", ids["a"][2]); !errors.Is(err, ErrSegmentUnknown) {
		t.Fatalf("a segment of an ended encode = %v", err)
	}
}

func TestVODPlaylistIsStaticAndComplete(t *testing.T) {
	layout := vodLayout(4_400)
	lines := vodPlaylist("s", layout, 2_000, "init", []string{"a", "b"})
	body := strings.Join(lines, "\n")
	for _, want := range []string{"#EXT-X-PLAYLIST-TYPE:VOD", "#EXT-X-ENDLIST", "#EXT-X-START:TIME-OFFSET=2.000,PRECISE=YES",
		`#EXT-X-MAP:URI="/api/v1/playback-sessions/s/resources/init"`, "#EXTINF:2.000,\n/api/v1/playback-sessions/s/resources/a",
		"#EXTINF:2.400,\n/api/v1/playback-sessions/s/resources/b", "#EXT-X-TARGETDURATION:2"} {
		if !strings.Contains(body, want) {
			t.Fatalf("playlist lacks %q:\n%s", want, body)
		}
	}
}

// vodRepository records every publication per session.
type vodRepository struct {
	deliveryRepositoryStub
	mu        sync.Mutex
	resources map[string]map[string]storage.CreatePlaybackResourceParams
	published chan string
	done      chan string
	failures  chan string
	markers   []storage.SceneMarker
}

func (r *vodRepository) ClaimPlaybackSession(_ context.Context, id string) (storage.PlaybackSessionWork, error) {
	work := r.work
	work.Session.ID = id
	return work, nil
}

func (r *vodRepository) record(id string, resources []storage.CreatePlaybackResourceParams) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if r.resources[id] == nil {
		r.resources[id] = map[string]storage.CreatePlaybackResourceParams{}
	}
	for _, resource := range resources {
		r.resources[id][resource.ID] = resource
	}
}

func (r *vodRepository) PublishPlaybackResources(_ context.Context, id string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	r.record(id, resources)
	select {
	case r.published <- id:
	default:
	}
	return nil, nil
}

func (r *vodRepository) CompletePlaybackSession(_ context.Context, id string,
	resources []storage.CreatePlaybackResourceParams) ([]storage.PlaybackResource, error) {
	r.record(id, resources)
	r.done <- id
	return nil, nil
}

func (r *vodRepository) FailPlaybackSession(_ context.Context, id string) error {
	r.failures <- id
	return nil
}

func (r *vodRepository) ListSceneMarkers(context.Context, string) ([]storage.SceneMarker, error) {
	return r.markers, nil
}

// byKind is the session's resources of kind, by sequence.
func (r *vodRepository) byKind(id, kind string) []storage.CreatePlaybackResourceParams {
	r.mu.Lock()
	defer r.mu.Unlock()
	var found []storage.CreatePlaybackResourceParams
	for _, resource := range r.resources[id] {
		if resource.Kind == kind {
			found = append(found, resource)
		}
	}
	sort.Slice(found, func(i, j int) bool { return found[i].SequenceNumber < found[j].SequenceNumber })
	return found
}

// TestVODPublishesTheWholeTitleAndEncodesOnDemand covers a VOD session end to
// end on a real-time encoder: the complete playlist from the first
// publication, a near segment, a far seek that restarts FFmpeg with scene
// time, a second viewer, then the complete package (I-frames, chapters,
// continuous timestamps, cache, cleanup).
func TestVODPublishesTheWholeTitleAndEncodesOnDemand(t *testing.T) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	source := t.TempDir()
	input := filepath.Join(source, "fixture.mp4")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
		"-f", "lavfi", "-i", "sine=frequency=440:sample_rate=48000", "-t", "30", "-c:v", "libx264", "-g", "250",
		"-pix_fmt", "yuv420p", "-c:a", "aac", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	// Real time, so the encoder is behind a far seek.
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-slow")
	invocations := filepath.Join(t.TempDir(), "invocations")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nprintf '%s\\n' \"$*\" >> "+shellQuote(invocations)+
		"\nexec "+shellQuote(ffmpeg)+" -re \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:              transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:              transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
		Subtitle:           transcode.Stream{Action: transcode.ActionOmit},
		ExpectedDurationMS: 30_000})
	end := int64(30_000)
	repository := &vodRepository{
		deliveryRepositoryStub: deliveryRepositoryStub{work: storage.PlaybackSessionWork{
			Session: storage.PlaybackSession{ID: "vod", Intent: "transcode", SceneID: "scene", EditionID: "edition",
				StreamPlanJSON: string(plan)},
			SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes)),
			Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mp4"}},
		}},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 4), failures: make(chan string, 4),
		markers: []storage.SceneMarker{{ID: "m1", Title: "Opening", StartMS: 0},
			{ID: "m2", Title: "Later", StartMS: 20_000, EndMS: &end}},
	}
	root, runtime := t.TempDir(), t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: runtime, PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true,
		Demand: NewDemandTracker()})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "vod-a"); err != nil {
		t.Fatal(err)
	}
	media := waitForVODMedia(t, repository, "vod-a")
	mediaBody := readVODResource(t, root, media)
	ids := vodSegmentIDs(t, mediaBody)
	if len(ids) != 15 || !strings.Contains(mediaBody, "#EXT-X-PLAYLIST-TYPE:VOD") ||
		!strings.Contains(mediaBody, "#EXT-X-ENDLIST") {
		t.Fatalf("the first publication is not the whole title:\n%s", mediaBody)
	}
	// A second viewer joins the same encode with its own index.
	if err := service.Start(context.Background(), "vod-b"); err != nil {
		t.Fatal(err)
	}
	otherIDs := vodSegmentIDs(t, readVODResource(t, root, waitForVODMedia(t, repository, "vod-b")))
	if len(otherIDs) != 15 || otherIDs[0] == ids[0] {
		t.Fatal("the second viewer did not get its own complete playlist")
	}
	// The master written with the first segments already names the
	// stream's codecs and resolution, from the stage's init.
	firstMaster := readVODResource(t, root, repository.byKind("vod-b", "master")[0])
	assertVODStreamLine(t, firstMaster)
	// No I-frame playlist before every segment exists: AVFoundation would
	// load its gaps, or fail trick play past its end.
	if strings.Contains(firstMaster, "I-FRAME") || len(repository.byKind("vod-b", "iframe_manifest")) != 0 {
		t.Fatalf("an incomplete on-demand package lists I-frames:\n%s", firstMaster)
	}

	await := func(session, id string) {
		t.Helper()
		for attempt := 0; ; attempt++ {
			err := service.AwaitSegment(context.Background(), session, id)
			if err == nil {
				return
			}
			// A player asks again after 503.
			if !errors.Is(err, ErrSegmentPending) || attempt == 4 {
				t.Fatalf("segment %s of %s: %v", id, session, err)
			}
		}
	}
	await("vod-a", ids[1])
	// Far ahead of the real-time encoder: it restarts at 22 s.
	restartAt := time.Now()
	await("vod-a", ids[11])
	t.Logf("far segment served after %s", time.Since(restartAt).Round(time.Millisecond))
	await("vod-a", ids[12])
	await("vod-b", otherIDs[12])
	await("vod-b", otherIDs[13])
	runs, _ := os.ReadFile(invocations)
	if !strings.Contains(string(runs), "-ss 22.000") || !strings.Contains(string(runs), "-start_number 11") {
		t.Fatalf("no encoder restart at the far segment:\n%s", runs)
	}
	segments := repository.byKind("vod-a", "segment")
	segmentByIndex := map[int]storage.CreatePlaybackResourceParams{}
	for _, segment := range segments {
		segmentByIndex[segment.SequenceNumber-1] = segment
	}
	initResource := repository.byKind("vod-a", "init")[0]
	for index, want := range map[int]float64{11: 22, 12: 24} {
		got := firstVideoTime(t, ffprobe, root, initResource, segmentByIndex[index])
		if got < want-0.1 || got > want+0.1 {
			t.Fatalf("segment %d starts at %.3f s, want %.0f s", index, got, want)
		}
	}

	for range 2 {
		select {
		case <-repository.done:
		case id := <-repository.failures:
			t.Fatalf("playback %s failed", id)
		case <-time.After(90 * time.Second):
			t.Fatal("the on-demand package never completed")
		}
	}
	finalMedia := repository.byKind("vod-a", "media")[0]
	if finalMedia.ID != media.ID || finalMedia.ChecksumSHA256 != media.ChecksumSHA256 {
		t.Fatal("the media playlist changed after its first publication")
	}
	segments = repository.byKind("vod-a", "segment")
	if len(segments) != 15 {
		t.Fatalf("%d segments published, want 15", len(segments))
	}
	// One init and every segment in order decode as one continuous stream.
	assertContinuousVOD(t, ffprobe, root, initResource, segments, 750)
	iframes := readVODResource(t, root, repository.byKind("vod-a", "iframe_manifest")[0])
	if strings.Count(iframes, "#EXT-X-BYTERANGE:") != 15 || strings.Contains(iframes, "#EXT-X-GAP") ||
		!strings.Contains(iframes, "#EXT-X-ENDLIST") {
		t.Fatalf("the final I-frame playlist does not cover every segment:\n%s", iframes)
	}
	master := readVODResource(t, root, repository.byKind("vod-a", "master")[0])
	if !strings.Contains(master, "com.apple.hls.chapters") || !strings.Contains(master, "#EXT-X-I-FRAME-STREAM-INF") {
		t.Fatalf("the master lost chapters or I-frames:\n%s", master)
	}
	assertVODStreamLine(t, master)
	if service.cachedPackageRoot(playbackPackageKey(repository.work)) == "" {
		t.Fatal("the complete package was not cached")
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		left := 0
		service.vodSessions.Range(func(any, any) bool { left++; return true })
		if left == 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d viewers still registered after completion", left)
		}
		time.Sleep(20 * time.Millisecond)
	}
	if err := service.Close(); err != nil {
		t.Fatal(err)
	}
	if entries, _ := os.ReadDir(runtime); len(entries) != 0 {
		t.Fatalf("staging left behind: %v", entries)
	}
}

func waitForVODMedia(t *testing.T, repository *vodRepository, session string) storage.CreatePlaybackResourceParams {
	t.Helper()
	deadline := time.After(30 * time.Second)
	for {
		if media := repository.byKind(session, "media"); len(media) == 1 {
			return media[0]
		}
		select {
		case <-repository.published:
		case id := <-repository.failures:
			t.Fatalf("playback %s failed before publication", id)
		case <-deadline:
			t.Fatalf("%s was never published", session)
		}
	}
}

// assertVODStreamLine checks the master's stream line lists every codec and
// the resolution, and that an I-frame line only repeats what it says.
func assertVODStreamLine(t *testing.T, master string) {
	t.Helper()
	stream := regexp.MustCompile(`(?m)^#EXT-X-STREAM-INF:.*CODECS="(avc1\.[0-9a-f]{6}),mp4a\.40\.2",RESOLUTION=320x180`).
		FindStringSubmatch(master)
	if stream == nil {
		t.Fatalf("the stream line lacks codecs or resolution:\n%s", master)
	}
	for _, line := range strings.Split(master, "\n") {
		if strings.HasPrefix(line, "#EXT-X-I-FRAME-STREAM-INF:") &&
			!strings.Contains(line, `CODECS="`+stream[1]+`",RESOLUTION=320x180,`) {
			t.Fatalf("the I-frame line does not match the stream line:\n%s", master)
		}
	}
}

func readVODResource(t *testing.T, root string, resource storage.CreatePlaybackResourceParams) string {
	t.Helper()
	body, err := os.ReadFile(filepath.Join(root, resource.StorageKey))
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func vodSegmentIDs(t *testing.T, playlist string) []string {
	t.Helper()
	var ids []string
	lines := strings.Split(playlist, "\n")
	for index, line := range lines {
		if strings.HasPrefix(line, "#EXTINF:") && index+1 < len(lines) {
			ids = append(ids, path.Base(lines[index+1]))
		}
	}
	return ids
}

// firstVideoTime is the first video presentation time of init + segment.
func firstVideoTime(t *testing.T, ffprobe, root string, init, segment storage.CreatePlaybackResourceParams) float64 {
	t.Helper()
	joined := filepath.Join(t.TempDir(), "joined.mp4")
	writeJoined(t, joined, root, init, segment)
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "packet=pts_time",
		"-of", "csv=p=0", joined).Output()
	if err != nil {
		t.Fatal(err)
	}
	first := -1.0
	for _, line := range strings.Fields(string(output)) {
		value, err := strconv.ParseFloat(strings.TrimSuffix(line, ","), 64)
		if err == nil && (first < 0 || value < first) {
			first = value
		}
	}
	return first
}

func writeJoined(t *testing.T, target, root string, resources ...storage.CreatePlaybackResourceParams) {
	t.Helper()
	file, err := os.Create(target)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	for _, resource := range resources {
		body, err := os.ReadFile(filepath.Join(root, resource.StorageKey))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := file.Write(body); err != nil {
			t.Fatal(err)
		}
	}
}

// assertContinuousVOD decodes init + segments and checks the video frames:
// about frames of them, rising, with no gap over two frames at 25 fps.
func assertContinuousVOD(t *testing.T, ffprobe, root string, init storage.CreatePlaybackResourceParams,
	segments []storage.CreatePlaybackResourceParams, frames int) {
	t.Helper()
	joined := filepath.Join(t.TempDir(), "joined.mp4")
	writeJoined(t, joined, root, append([]storage.CreatePlaybackResourceParams{init}, segments...)...)
	output, err := exec.Command(ffprobe, "-v", "error", "-select_streams", "v:0", "-show_entries", "frame=pts_time",
		"-of", "csv=p=0", joined).Output()
	if err != nil {
		t.Fatalf("the package does not decode: %v", err)
	}
	var times []float64
	for _, line := range strings.Fields(string(output)) {
		if value, err := strconv.ParseFloat(strings.TrimSuffix(line, ","), 64); err == nil {
			times = append(times, value)
		}
	}
	sort.Float64s(times)
	if len(times) < frames-2 || len(times) > frames+2 {
		t.Fatalf("%d frames decoded, want about %d", len(times), frames)
	}
	for index := 1; index < len(times); index++ {
		if gap := times[index] - times[index-1]; gap > 0.081 {
			t.Fatalf("a %.3f s gap at %.3f s", gap, times[index-1])
		}
	}
	if times[0] > 0.05 || times[len(times)-1] < float64(frames)/25-0.1 {
		t.Fatalf("frames cover %.3f to %.3f s", times[0], times[len(times)-1])
	}
}

// TestVODStartsLaterAndSeeksBack: a session with a start position lists the
// whole title from 0 with EXT-X-START there, encodes from the start first,
// and a seek back restarts the encoder behind it.
func TestVODStartsLaterAndSeeksBack(t *testing.T) {
	t.Run("standard", func(t *testing.T) { testLaterStart(t, 0, 2) })
	t.Run("software HD", func(t *testing.T) { testLaterStart(t, 1920, 1) })
}

func testLaterStart(t *testing.T, width int64, seconds int) {
	t.Parallel()
	ffmpeg, err := exec.LookPath("ffmpeg")
	if err != nil {
		t.Skip("ffmpeg unavailable")
	}
	ffprobe, err := exec.LookPath("ffprobe")
	if err != nil {
		t.Skip("ffprobe unavailable")
	}
	source := t.TempDir()
	input := filepath.Join(source, "fixture.mkv")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", "testsrc2=size=320x180:rate=25",
		"-t", "20", "-c:v", "libx264", "-g", "250", "-pix_fmt", "yuv420p", input).CombinedOutput(); err != nil {
		t.Fatalf("create fixture: %v %s", err, output)
	}
	bytes, err := os.ReadFile(input)
	if err != nil {
		t.Fatal(err)
	}
	wrapper := filepath.Join(t.TempDir(), "ffmpeg-slow")
	if err := os.WriteFile(wrapper, []byte("#!/bin/sh\nexec "+shellQuote(ffmpeg)+" -re \"$@\"\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	plan, _ := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionOmit},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}, ExpectedDurationMS: 20_000, SourceWidth: width})
	work := storage.PlaybackSessionWork{
		Session: storage.PlaybackSession{ID: "later", Executor: "software", Intent: "transcode", StreamPlanJSON: string(plan),
			StartPositionMS: 12_000},
		SourceSHA256: fmt.Sprintf("%x", sha256.Sum256(bytes)),
		Locations:    []storage.PlaybackLocation{{SourceRoot: source, RelativePath: "fixture.mkv"}},
	}
	repository := &vodRepository{deliveryRepositoryStub: deliveryRepositoryStub{work: work},
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 2), failures: make(chan string, 2)}
	root := t.TempDir()
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: wrapper, FFprobePath: ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: root, Timeout: 2 * time.Minute, Concurrency: 1, VOD: true})
	if err != nil {
		t.Fatal(err)
	}
	defer service.Close()
	if err := service.Start(context.Background(), "later"); err != nil {
		t.Fatal(err)
	}
	media := readVODResource(t, root, waitForVODMedia(t, repository, "later"))
	ids := vodSegmentIDs(t, media)
	if len(ids) != 20/seconds || !strings.Contains(media, "#EXT-X-START:TIME-OFFSET=12.000,PRECISE=YES") ||
		strings.Contains(media, "#EXT-X-GAP") {
		t.Fatalf("not the whole title with its start:\n%s", media)
	}
	master := repository.byKind("later", "master")[0]
	if master.MetadataJSON != fmt.Sprintf(`{"openingSequence":%d}`, 12/seconds+1) {
		t.Fatalf("wrong resume sequence: %s", master.MetadataJSON)
	}
	first := repository.byKind("later", "segment")
	if len(first) == 0 || int(first[0].SequenceNumber) != 12/seconds+1 {
		t.Fatalf("the first publication does not start at 12 seconds: %+v", first)
	}
	for attempt := 0; ; attempt++ {
		err := service.AwaitSegment(context.Background(), "later", ids[4/seconds])
		if err == nil {
			break
		}
		if !errors.Is(err, ErrSegmentPending) || attempt == 4 {
			t.Fatalf("seek back: %v", err)
		}
	}
	initResource := repository.byKind("later", "init")[0]
	var back storage.CreatePlaybackResourceParams
	for _, segment := range repository.byKind("later", "segment") {
		if int(segment.SequenceNumber) == 4/seconds+1 {
			back = segment
		}
	}
	if got := firstVideoTime(t, ffprobe, root, initResource, back); got < 3.9 || got > 4.1 {
		t.Fatalf("the segment behind the start begins at %.3f s, want 4 s", got)
	}
	select {
	case <-repository.done:
	case id := <-repository.failures:
		t.Fatalf("playback %s failed", id)
	case <-time.After(60 * time.Second):
		t.Fatal("the on-demand package never completed")
	}
	assertContinuousVOD(t, ffprobe, root, initResource, repository.byKind("later", "segment"), 500)
	if service.cachedPackageRoot(playbackPackageKey(work)) != "" {
		t.Fatal("a package from 0 was cached under its later start's key")
	}
}
