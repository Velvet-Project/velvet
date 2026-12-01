package playback

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func ms(value int64) *int64 { return &value }

type chapterRepository struct {
	deliveryRepositoryStub
	markers []storage.SceneMarker
	err     error
}

func (r *chapterRepository) ListSceneMarkers(_ context.Context, sceneID string) ([]storage.SceneMarker, error) {
	if sceneID != "scene" {
		return nil, errors.New("unexpected scene")
	}
	return r.markers, r.err
}

func TestHLSChaptersFollowAppleFormatAndEditionTiming(t *testing.T) {
	markers := []storage.SceneMarker{
		{ID: "c", Title: "  Third\n part ", StartMS: 90_000},
		{ID: "a", Title: "Intro", StartMS: 0, EndMS: ms(5_000)},
		{ID: "b", Title: "Middle", StartMS: 30_000, EditionTimings: []storage.SceneMarkerEditionTiming{
			{EditionID: "other", StartMS: 1}, {EditionID: "cut", StartMS: 20_500, EndMS: ms(60_000)}}},
		{ID: "d", Title: "   ", StartMS: 95_000},
		{ID: "e", Title: "Late", StartMS: 120_000},
		{ID: "f", Title: "Same start", StartMS: 90_000},
	}
	body, err := hlsChapters(markers, "cut", 100_000)
	if err != nil {
		t.Fatal(err)
	}
	// "c" and "f" share a start: by ID, "c" ends where "f" starts and is
	// dropped. "f" still ends at untitled "d"; "e" starts past the end.
	want := `[{"chapter":1,"start-time":0,"duration":5,"titles":[{"language":"und","title":"Intro"}]},` +
		`{"chapter":2,"start-time":20.5,"duration":39.5,"titles":[{"language":"und","title":"Middle"}]},` +
		`{"chapter":3,"start-time":90,"duration":5,"titles":[{"language":"und","title":"Same start"}]}]`
	if string(body) != want {
		t.Fatalf("chapters =\n%s\nwant\n%s", body, want)
	}
	// Unknown duration: the last chapter runs to the end of the stream.
	body, _ = hlsChapters(markers[:1], "", 0)
	if string(body) != `[{"chapter":1,"start-time":90,"titles":[{"language":"und","title":"Third part"}]}]` {
		t.Fatalf("open-ended chapter = %s", body)
	}
	if body, err := hlsChapters(nil, "", 1000); body != nil || err != nil {
		t.Fatalf("no markers gave %s, %v", body, err)
	}
}

func TestHLSChaptersListEachTitleInItsLanguageAndUndetermined(t *testing.T) {
	body, err := hlsChapters([]storage.SceneMarker{
		{ID: "a", Title: "Intro", TitleLanguage: "en", StartMS: 0},
		{ID: "b", Title: "Mitte", TitleLanguage: "de", StartMS: 10_000},
		{ID: "c", Title: "Unknown", StartMS: 20_000},
	}, "", 30_000)
	if err != nil {
		t.Fatal(err)
	}
	want := `[{"chapter":1,"start-time":0,"duration":10,"titles":[{"language":"en","title":"Intro"},{"language":"und","title":"Intro"}]},` +
		`{"chapter":2,"start-time":10,"duration":10,"titles":[{"language":"de","title":"Mitte"},{"language":"und","title":"Mitte"}]},` +
		`{"chapter":3,"start-time":20,"duration":10,"titles":[{"language":"und","title":"Unknown"}]}]`
	if string(body) != want {
		t.Fatalf("chapters =\n%s\nwant\n%s", body, want)
	}
}

// chapterStage is a minimal package stage; segments need not decode.
func chapterStage(t *testing.T) string {
	t.Helper()
	root := t.TempDir()
	for name, body := range map[string]string{
		"media.m3u8": "#EXTM3U\n#EXT-X-VERSION:7\n#EXT-X-TARGETDURATION:2\n#EXT-X-MAP:URI=\"init.mp4\"\n" +
			"#EXTINF:2.000,\nsegment-000000.m4s\n#EXT-X-ENDLIST\n",
		"init.mp4": "init", "segment-000000.m4s": "segment",
	} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func TestMasterListsChaptersOnlyWhenPublishedWithIt(t *testing.T) {
	document := `[{"chapter":1,"start-time":0,"titles":[{"language":"und","title":"Intro"}]}]`
	for _, test := range []struct {
		name, staged string
		listed       bool
	}{
		{"chapters", document, true},
		{"none", "", false},
		{"invalid", "{not json", false},
		{"not an array", `{"start-time":0}`, false},
	} {
		t.Run(test.name, func(t *testing.T) {
			root := chapterStage(t)
			if test.staged != "" {
				if err := os.WriteFile(filepath.Join(root, chaptersStageName), []byte(test.staged), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			resources, err := rewritePlaybackPackage(context.Background(), "session", root, 0)
			if err != nil {
				t.Fatalf("chapters failed packaging: %v", err)
			}
			master, _ := resourceOfKind(t, resources, "master")
			masterBody := readResource(t, root, master)
			chapters, ok := resourceOfKind(t, resources, "chapters")
			if ok != test.listed || strings.Contains(masterBody, "SESSION-DATA") != test.listed {
				t.Fatalf("chapters listed=%v resource=%v:\n%s", test.listed, ok, masterBody)
			}
			if !test.listed {
				return
			}
			line := `#EXT-X-SESSION-DATA:DATA-ID="com.apple.hls.chapters",URI="/api/v1/playback-sessions/session/resources/` +
				chapters.ID + `"` + "\n"
			if !strings.HasPrefix(masterBody, "#EXTM3U\n#EXT-X-VERSION:7\n"+line) {
				t.Fatalf("master lacks the chapter line:\n%s", masterBody)
			}
			if chapters.ContentType != "application/json" || chapters.SequenceNumber != 0 ||
				len(chapters.ChecksumSHA256) != 64 || readResource(t, root, chapters) != document {
				t.Fatalf("chapter resource = %+v", chapters)
			}
		})
	}
}

func chapterPlan(t *testing.T, durationMS int64) string {
	t.Helper()
	plan, err := json.Marshal(transcode.Plan{Intent: transcode.IntentTranscode,
		Video: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "h264"}, ExpectedDurationMS: durationMS})
	if err != nil {
		t.Fatal(err)
	}
	return string(plan)
}

// An offset session keeps scene time: its playlist starts with gaps, and
// chapter times are not shifted by the start position.
func TestOffsetSessionChaptersStayOnSceneTime(t *testing.T) {
	repository := &chapterRepository{markers: []storage.SceneMarker{
		{ID: "a", Title: "Before start", StartMS: 1_000}, {ID: "b", Title: "After start", StartMS: 6_000}}}
	service := &DeliveryService{repository: repository}
	session := storage.PlaybackSession{ID: "session", SceneID: "scene", StartPositionMS: 4_000,
		StreamPlanJSON: chapterPlan(t, 10_000)}
	root := chapterStage(t)
	stageChapters(root, service.sessionChapters(context.Background(), session))
	resources, err := rewritePlaybackSnapshot(context.Background(), "session", root, 0,
		map[string]namedPlaybackResource{}, map[string]string{}, nil, 10_000, session.StartPositionMS)
	if err != nil {
		t.Fatal(err)
	}
	chapters, ok := resourceOfKind(t, resources, "chapters")
	if !ok {
		t.Fatal("offset session has no chapters")
	}
	want := `[{"chapter":1,"start-time":1,"duration":5,"titles":[{"language":"und","title":"Before start"}]},` +
		`{"chapter":2,"start-time":6,"duration":4,"titles":[{"language":"und","title":"After start"}]}]`
	if body := readResource(t, root, chapters); body != want {
		t.Fatalf("offset chapters = %s", body)
	}
	media, _ := resourceOfKind(t, resources, "media")
	if !strings.Contains(readResource(t, root, media), "#EXT-X-GAP") {
		t.Fatal("offset media playlist does not start at scene time 0")
	}
}

// The chapter document is published in the same call as the first master
// that lists it, and a marker failure only omits it.
func TestPublisherPublishesChaptersWithTheirMaster(t *testing.T) {
	for _, failing := range []bool{false, true} {
		repository := &chapterRepository{markers: []storage.SceneMarker{{ID: "a", Title: "Intro", StartMS: 0}}}
		if failing {
			repository.err = errors.New("catalog unavailable")
		}
		service := &DeliveryService{repository: repository, config: DeliveryConfig{PersistentRoot: t.TempDir()}}
		session := storage.PlaybackSession{ID: "session", SceneID: "scene", Purpose: storage.PlaybackPurposeDownload,
			StreamPlanJSON: chapterPlan(t, 2_000)}
		publisher := &packagePublisher{service: service, repository: nil, session: session, raw: chapterStage(t),
			destination: filepath.Join(service.config.PersistentRoot, "playback", "session"),
			names:       map[string]namedPlaybackResource{}, checksums: map[string]string{}, iframes: newIFrameIndex(),
			published: map[string]string{}}
		if err := publisher.publish(context.Background(), true); err != nil {
			t.Fatalf("failing=%v: %v", failing, err)
		}
		completed := repository.completed
		master, _ := resourceOfKind(t, completed, "master")
		body, err := os.ReadFile(filepath.Join(service.config.PersistentRoot, filepath.FromSlash(master.StorageKey)))
		if err != nil {
			t.Fatal(err)
		}
		chapters, ok := resourceOfKind(t, completed, "chapters")
		if ok == failing || strings.Contains(string(body), "com.apple.hls.chapters") == failing {
			t.Fatalf("failing=%v: chapters=%v master:\n%s", failing, ok, body)
		}
		if !failing && !strings.Contains(string(body), "/resources/"+chapters.ID+`"`) {
			t.Fatalf("master lists another chapter resource:\n%s", body)
		}
	}
}
