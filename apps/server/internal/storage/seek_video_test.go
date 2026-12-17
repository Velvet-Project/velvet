package storage_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type seekVideoFixture struct {
	config   storage.Config
	database *storage.Database
	library  storage.Library
	source   storage.LibrarySource
}

func newSeekVideoFixture(t *testing.T) seekVideoFixture {
	t.Helper()
	ctx := context.Background()
	config := storagetest.Config(t)
	database, err := storage.Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Seek videos"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	return seekVideoFixture{config: config, database: database, library: library, source: source}
}

// addVideo observes and inspects one video and returns its scene, blob and rendition.
func (fixture seekVideoFixture) addVideo(t *testing.T, name string, digit byte, inspection storage.InspectionResult) (string, string, string) {
	t.Helper()
	ctx := context.Background()
	now := time.Now().UTC()
	if err := fixture.database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: fixture.library.ID,
		SourceID: fixture.source.ID, RelativePath: name, SHA256: strings.Repeat(string(digit), 64), Size: 100,
		ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	pending, err := fixture.database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	inspection.BlobID = pending.BlobID
	if err := fixture.database.CompleteInspection(ctx, inspection); err != nil {
		t.Fatal(err)
	}
	page, err := fixture.database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID, Limit: 200})
	if err != nil {
		t.Fatal(err)
	}
	for _, scene := range page.Items {
		graph, err := fixture.database.GetCanonicalSceneGraph(ctx, scene.ID)
		if err != nil {
			t.Fatal(err)
		}
		for _, edition := range graph.Editions {
			for _, presentation := range edition.Presentations {
				for _, rendition := range presentation.Renditions {
					if rendition.Rendition.BlobID == pending.BlobID {
						return scene.ID, rendition.Rendition.BlobID, rendition.Rendition.ID
					}
				}
			}
		}
	}
	t.Fatalf("no rendition for %s", name)
	return "", "", ""
}

func vrInspection(stereo string) storage.InspectionResult {
	return storage.InspectionResult{Container: "mp4", VideoCodec: "hevc", Width: 8192, Height: 4096,
		DurationMS: 600_000, Projection: "equirectangular_180", StereoMode: stereo}
}

func flatInspection() storage.InspectionResult {
	return storage.InspectionResult{Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 300_000}
}

func seekVideoIdentity(t *testing.T, asset storage.GeneratedAsset) map[string]any {
	t.Helper()
	var identity map[string]any
	if err := json.Unmarshal(asset.Parameters, &identity); err != nil {
		t.Fatal(err)
	}
	return identity
}

// A seek video is a full-length, one-eye, small video whose
// geometry the server chooses from the presentation.
func TestSeekVideoIdentityKeepsTheLeftEyeOfVRAndShrinksFlat(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	_, vrBlob, vrRendition := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	_, flatBlob, flatRendition := fixture.addVideo(t, "flat.mp4", 'b', flatInspection())

	vr, vrJob, created, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, vrBlob, "vr",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: vrRendition})
	if err != nil || !created || vr.Type != "seek_video" || vr.GeneratorVersion != "seek-video-v1" {
		t.Fatalf("request VR seek video: %#v %v %v", vr, created, err)
	}
	identity := seekVideoIdentity(t, vr)
	if identity["width"] != float64(480) || identity["height"] != float64(480) ||
		identity["durationMs"] != float64(600_000) || identity["eye"] != "left_half" {
		t.Fatalf("VR seek video identity = %v", identity)
	}
	again, againJob, created, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, vrBlob, "vr",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: vrRendition})
	if err != nil || created || again.ID != vr.ID || againJob.ID != vrJob.ID {
		t.Fatalf("repeated seek video request duplicated work: %v %v", created, err)
	}

	flat, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, flatBlob, "flat",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: flatRendition})
	if err != nil {
		t.Fatal(err)
	}
	identity = seekVideoIdentity(t, flat)
	if identity["width"] != float64(320) || identity["height"] != float64(320) || identity["eye"] != nil {
		t.Fatalf("flat seek video identity = %v", identity)
	}

	if _, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, flatBlob, "sized",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: flatRendition, Width: 1920}); err == nil {
		t.Fatal("a client chose a seek video's geometry")
	}
}

func TestSeekVideoEyeFollowsLayoutAndEyeOrder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ layout, order, eye string }{
		{"side_by_side", "left_first", storage.SeekVideoEyeLeftHalf},
		{"side_by_side", "unspecified", storage.SeekVideoEyeLeftHalf},
		{"side_by_side", "right_first", storage.SeekVideoEyeRightHalf},
		{"top_bottom", "left_first", storage.SeekVideoEyeTopHalf},
		{"top_bottom", "right-first", storage.SeekVideoEyeBottomHalf},
		{"mono", "not_applicable", ""},
	} {
		if eye := storage.SeekVideoEye(test.layout, test.order); eye != test.eye {
			t.Fatalf("SeekVideoEye(%q, %q) = %q, want %q", test.layout, test.order, eye, test.eye)
		}
	}
}

// The walk asks for VR seek videos first; flat ones come on demand.
func TestSeekVideoWalkListsOnlyVRRenditionsStillWithoutOne(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	_, vrBlob, vrRendition := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	fixture.addVideo(t, "flat.mp4", 'b', flatInspection())

	targets, next, err := fixture.database.ListSeekVideoTargetPage(ctx, storage.SeekVideoTargetPage{Limit: 100, MaxTargets: 10})
	if err != nil || next != "" || len(targets) != 1 || targets[0].RenditionID != vrRendition ||
		targets[0].BlobID != vrBlob || targets[0].LibraryID != fixture.library.ID {
		t.Fatalf("walk targets = %#v next=%q err=%v", targets, next, err)
	}
	if _, _, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, vrBlob, "vr",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: vrRendition}); err != nil {
		t.Fatal(err)
	}
	targets, _, err = fixture.database.ListSeekVideoTargetPage(ctx, storage.SeekVideoTargetPage{Limit: 100, MaxTargets: 10})
	if err != nil || len(targets) != 0 {
		t.Fatalf("a requested seek video was listed again: %#v %v", targets, err)
	}
}

// Seek video jobs wait in their own lane, never in the lane of
// covers, previews and captions, and never ahead of interactive work.
func TestSeekVideoJobsRunInTheirOwnBackgroundLane(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	_, blob, rendition := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	_, job, _, err := fixture.database.RequestSeekAsset(ctx, fixture.library.ID, blob, "vr",
		storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: rendition})
	if err != nil {
		t.Fatal(err)
	}
	contains := func(lane storage.GeneratedAssetJobLane) bool {
		jobs, err := fixture.database.ListRunnableGeneratedAssetJobs(ctx, lane, 50)
		if err != nil {
			t.Fatal(err)
		}
		for _, listed := range jobs {
			if listed.ID == job.ID {
				return true
			}
		}
		return false
	}
	if !contains(storage.GeneratedAssetJobLaneSeekVideo) {
		t.Fatal("seek video job is missing from its lane")
	}
	for _, lane := range []storage.GeneratedAssetJobLane{storage.GeneratedAssetJobLaneBackground,
		storage.GeneratedAssetJobLaneSprite, storage.GeneratedAssetJobLaneInteractive, storage.GeneratedAssetJobLaneFingerprint} {
		if contains(lane) {
			t.Fatalf("seek video job also listed in the %s lane", lane)
		}
	}
	resolved, err := fixture.database.ResolveSeekVideoRendition(ctx, "missing", rendition)
	if err == nil {
		t.Fatalf("resolved a rendition of another scene: %#v", resolved)
	}
}

// "Latest Releases" needs scenes ordered by release date, not
// by when they were added.
func TestScenePageSortsByResolvedReleaseDate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	older, _, _ := fixture.addVideo(t, "older.mp4", 'a', flatInspection())
	undated, _, _ := fixture.addVideo(t, "undated.mp4", 'b', flatInspection())
	newer, _, _ := fixture.addVideo(t, "newer.mp4", 'c', flatInspection())
	for sceneID, date := range map[string]string{older: "2019-05-01", newer: "2024-02-03"} {
		value := date
		if _, err := fixture.database.UpdateScene(ctx, sceneID, storage.UpdateSceneParams{Title: "Scene " + date,
			Actor: "test", SceneMetadataPatch: storage.SceneMetadataPatch{ReleaseDate: &value}}); err != nil {
			t.Fatal(err)
		}
	}
	ids := func(page storage.ScenePage) []string {
		result := make([]string, len(page.Items))
		for index, item := range page.Items {
			result[index] = item.ID
		}
		return result
	}
	page, err := fixture.database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 10, Sort: "release_date", Direction: "desc"})
	if err != nil {
		t.Fatal(err)
	}
	if got := ids(page); len(got) != 3 || got[0] != newer || got[1] != older || got[2] != undated {
		t.Fatalf("release order = %v, want newer, older, undated", got)
	}
	if page.Items[0].ReleaseDate != "2024-02-03" {
		t.Fatalf("release date not hydrated: %#v", page.Items[0])
	}
	first, err := fixture.database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 1, Sort: "release_date", Direction: "desc"})
	if err != nil || !first.HasMore || first.LastSortValue != `"2024-02-03"` || ids(first)[0] != newer {
		t.Fatalf("first release page = %v %q %v", ids(first), first.LastSortValue, err)
	}
	second, err := fixture.database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 1, Sort: "release_date", Direction: "desc", AfterValue: first.LastSortValue, AfterID: newer})
	if err != nil || len(second.Items) != 1 || second.Items[0].ID != older {
		t.Fatalf("second release page = %v %v", ids(second), err)
	}
}

// Browse pages carry each scene's projections, so
// DeoVR can leave out a cubemap scene instead of listing a dead link.
func TestScenePagesCarryPresentationProjections(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	vr, _, _ := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	flat, _, _ := fixture.addVideo(t, "flat.mp4", 'b', flatInspection())
	page, err := fixture.database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: fixture.library.ID,
		Limit: 10})
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, item := range page.Items {
		got[item.ID] = item.Projections
	}
	if len(got[vr]) != 1 || got[vr][0] != "equirectangular_180" || len(got[flat]) != 1 || got[flat][0] != "rectilinear" {
		t.Fatalf("scene projections = %v", got)
	}
	// And their frame formats, with the eye order.
	formats := map[string][]storage.PresentationFormat{}
	for _, item := range page.Items {
		formats[item.ID] = item.PresentationFormats
	}
	if len(formats[vr]) != 1 || formats[vr][0].Projection != "equirectangular_180" ||
		formats[vr][0].StereoLayout != "side_by_side" || formats[vr][0].EyeOrder == "" ||
		len(formats[flat]) != 1 || formats[flat][0].StereoLayout != "mono" {
		t.Fatalf("scene presentation formats = %+v", formats)
	}
}

// A scene's renditions carry the nominal frame rate
// beside the average, so DeoVR fits H.264 at the rate frames really arrive.
func TestRenditionsCarryTheNominalFrameRate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	inspection := vrInspection("side_by_side")
	inspection.FrameRate, inspection.NominalFrameRate = "181/4", "90/1"
	sceneID, _, renditionID := fixture.addVideo(t, "vr_180_sbs.mp4", 'a', inspection)
	graph, err := fixture.database.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				if rendition.Rendition.ID == renditionID {
					if rendition.Rendition.FrameRate != "181/4" || rendition.Rendition.NominalFrameRate != "90/1" {
						t.Fatalf("rendition frame rates = %q, %q", rendition.Rendition.FrameRate,
							rendition.Rendition.NominalFrameRate)
					}
					return
				}
			}
		}
	}
	t.Fatal("rendition not found")
}

func TestSeekVideoRetentionAllowsOnDemandRebuild(t *testing.T) {
	ctx := context.Background()
	f := newSeekVideoFixture(t)
	db := f.database
	_, blob, rendition := f.addVideo(t, "vr_180_sbs.mp4", 'a', vrInspection("side_by_side"))
	request := func() storage.GeneratedAsset {
		a, _, _, err := db.RequestSeekAsset(ctx, f.library.ID, blob, "vr", storage.SeekAssetParameters{Kind: storage.SeekAssetVideo, RenditionID: rendition})
		if err != nil {
			t.Fatal(err)
		}
		return a
	}
	a := request()
	if _, err := db.ClaimGeneratedAsset(ctx, a.ID, a.JobID); err != nil {
		t.Fatal(err)
	}
	if err := db.StartGeneratedAssetAttempt(ctx, a.ID, a.JobID, "software", "software:seek"); err != nil {
		t.Fatal(err)
	}
	if _, err := db.CompleteGeneratedAsset(ctx, a.ID, a.JobID, a.ID+".mp4", strings.Repeat("a", 64), 65<<30); err != nil {
		t.Fatal(err)
	}
	calls := 0
	remove := func(_ context.Context, key string) error {
		if key != a.ID+".mp4" {
			t.Fatal(key)
		}
		calls++
		if calls == 1 {
			return context.DeadlineExceeded
		}
		return nil
	}
	now := time.Now()
	for i, want := range []int64{0, 0, 1, 0} {
		n, err := db.PruneGeneratedVideos(ctx, now.Add(time.Duration(i)*48*time.Hour), 10, remove)
		if err != nil || n != want || i == 0 && calls != 0 {
			t.Fatalf("pass %d: removed %d calls %d err %v", i, n, calls, err)
		}
	}
	targets, _, err := db.ListSeekVideoTargetPage(ctx, storage.SeekVideoTargetPage{Limit: 100, MaxTargets: 10})
	if err != nil || len(targets) != 0 {
		t.Fatalf("walk requeued evicted output: %v %v", targets, err)
	}
	// The jobs service repairs a stale result through launchPresentationAsset.
	stale := request()
	if stale.Status != "stale" || stale.StaleAt == nil {
		t.Fatal(stale)
	}
	next, _, created, err := db.RegenerateThumbnail(ctx, f.library.ID, stale.ID, "presentation-repair-"+stale.ID, false)
	if err != nil || !created {
		t.Fatalf("repair failed: %v %v", created, err)
	}
	if next.Status != "pending" || next.JobID == a.JobID {
		t.Fatalf("no rebuild: %+v", next)
	}
}
