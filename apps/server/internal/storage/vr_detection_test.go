package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// VR detection runs on PostgreSQL: these tests need
// VELVET_TEST_POSTGRES_DSN or VELVET_TEST_POSTGRES_ADMIN_DSN.

type vrFixture struct {
	path            string
	width, height   int64
	probeProjection string
}

type vrScanned struct {
	sceneID, editionID, presentationID, renditionID, blobID, locationID string
}

func openVRDatabase(t *testing.T) *storage.Database {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatalf("open postgres: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func createVRSource(t *testing.T, database *storage.Database, libraryID, name string, vrLibrary bool) storage.LibrarySource {
	t.Helper()
	source, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		LibraryID: libraryID, Name: name, Kind: storage.LibrarySourceKindFilesystem, Locator: "/media/" + name,
		Enabled: true, VRLibrary: vrLibrary})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	if source.VRLibrary != vrLibrary {
		t.Fatalf("source VR library = %t, want %t", source.VRLibrary, vrLibrary)
	}
	return source
}

// scanVRFixtures scans one source holding fixtures, completes each file's
// inspection with its frame size and probe, drains the VR re-evaluation
// queue, and returns each file's graph by path. Every file gets an OSHash and
// an MD5.
func scanVRFixtures(t *testing.T, database *storage.Database, libraryID, sourceID string,
	fixtures ...vrFixture) map[string]vrScanned {
	t.Helper()
	ctx := context.Background()
	job, created, err := database.StartSourceScanJob(ctx, libraryID, sourceID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", job, err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("mark scan running: %v", err)
	}
	now := time.Now().UTC()
	files := make([]storage.ObservedFile, 0, len(fixtures))
	byPath := map[string]vrFixture{}
	for index, fixture := range fixtures {
		byPath[fixture.path] = fixture
		digest := fmt.Sprintf("%s%056x", sourceID[:8], index+1)
		files = append(files, storage.ObservedFile{ScanID: job.ID, LibraryID: libraryID, SourceID: sourceID,
			RelativePath: fixture.path, SHA256: digest, Size: int64(1000 + index), ModifiedAt: now, ObservedAt: now,
			Fingerprints: []storage.MediaFingerprintInput{
				{Algorithm: storage.FingerprintOSHash, AlgorithmVersion: "1", Value: fmt.Sprintf("%016x", index+1)},
				{Algorithm: storage.FingerprintMD5, AlgorithmVersion: "1", Value: digest[:32]},
			}})
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatalf("commit observed files: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID},
		storage.ScanCounters{ObservedFiles: int64(len(files))}); err != nil {
		t.Fatalf("complete scan: %v", err)
	}
	blobByPath := map[string]string{}
	for range fixtures {
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection: %v", err)
		}
		path := work.Locations[0].RelativePath
		fixture := byPath[path]
		if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
			DurationMS: 600_000, VideoCodec: "hevc", Width: fixture.width, Height: fixture.height,
			Projection: fixture.probeProjection, Audio: []storage.AudioStream{{Codec: "aac", Channels: 2}}}); err != nil {
			t.Fatalf("complete inspection of %s: %v", path, err)
		}
		blobByPath[path] = work.BlobID
	}
	drainVRQueue(t, database)
	return findVRScanned(t, database, libraryID, blobByPath)
}

func findVRScanned(t *testing.T, database *storage.Database, libraryID string, blobByPath map[string]string) map[string]vrScanned {
	t.Helper()
	scenes, err := database.ListScenes(context.Background(), libraryID)
	if err != nil {
		t.Fatalf("list scenes: %v", err)
	}
	result := map[string]vrScanned{}
	for _, scene := range scenes {
		graph, err := database.GetCanonicalSceneGraph(context.Background(), scene.ID)
		if err != nil {
			t.Fatalf("read graph: %v", err)
		}
		for _, edition := range graph.Editions {
			for _, presentation := range edition.Presentations {
				for _, rendition := range presentation.Renditions {
					for path, blobID := range blobByPath {
						if rendition.Rendition.BlobID != blobID {
							continue
						}
						scanned := vrScanned{sceneID: scene.ID, editionID: edition.Edition.ID,
							presentationID: presentation.Presentation.ID, renditionID: rendition.Rendition.ID, blobID: blobID}
						if len(rendition.Availability.AvailableLocations) > 0 {
							scanned.locationID = rendition.Availability.AvailableLocations[0].ID
						}
						result[path] = scanned
					}
				}
			}
		}
	}
	if len(result) != len(blobByPath) {
		t.Fatalf("found %d of %d scanned files", len(result), len(blobByPath))
	}
	return result
}

type vrState struct {
	kind, projection, stereo, lens, label, origin string
	horizontalFOV                                 float64
}

func readVRState(t *testing.T, database *storage.Database, scanned vrScanned) vrState {
	t.Helper()
	graph, err := database.GetCanonicalSceneGraph(context.Background(), scanned.sceneID)
	if err != nil {
		t.Fatalf("read graph: %v", err)
	}
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			if presentation.Presentation.ID != scanned.presentationID {
				continue
			}
			state := vrState{kind: presentation.Presentation.Kind, projection: presentation.Presentation.Projection,
				stereo: presentation.Presentation.StereoLayout, lens: presentation.Presentation.LensProfile,
				label: presentation.Renditions[0].Rendition.Label, horizontalFOV: presentation.Presentation.HorizontalFOV}
			if presentation.ProjectionEvidence != nil {
				state.origin = presentation.ProjectionEvidence.Origin
			}
			return state
		}
	}
	t.Fatalf("presentation %s is missing", scanned.presentationID)
	return vrState{}
}

func assertVRState(t *testing.T, database *storage.Database, name string, scanned vrScanned, kind, projection,
	stereo, origin string) {
	t.Helper()
	state := readVRState(t, database, scanned)
	if state.kind != kind || state.projection != projection || state.stereo != stereo || state.origin != origin {
		t.Fatalf("%s = %#v, want %s %s %s %s", name, state, kind, projection, stereo, origin)
	}
}

// setSceneTags sets a scene's tags, which queues the scene when a VR tag
// changed, and drains the queue, as the job service's next recovery pass
// does.
func setSceneTags(t *testing.T, database *storage.Database, sceneID string, tagIDs ...string) {
	t.Helper()
	queueSceneTags(t, database, sceneID, tagIDs...)
	drainVRQueue(t, database)
}

// queueSceneTags sets a scene's tags without draining the queue.
func queueSceneTags(t *testing.T, database *storage.Database, sceneID string, tagIDs ...string) {
	t.Helper()
	if tagIDs == nil {
		tagIDs = []string{}
	}
	if err := database.SetSceneCatalogEntities(context.Background(), sceneID, storage.CatalogEntityTag, tagIDs); err != nil {
		t.Fatalf("set scene tags: %v", err)
	}
}

func createVRTag(t *testing.T, database *storage.Database, libraryID, name string) storage.CatalogEntity {
	t.Helper()
	tag, err := database.CreateCatalogEntity(context.Background(), storage.CreateCatalogEntityParams{
		LibraryID: libraryID, Kind: storage.CatalogEntityTag, Name: name})
	if err != nil {
		t.Fatalf("create tag %s: %v", name, err)
	}
	return tag
}

func TestVRLibrarySourceAndTagRules(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR rules"})
	if err != nil {
		t.Fatal(err)
	}
	vrSource := createVRSource(t, database, library.ID, "vr-scenes", true)
	flatSource := createVRSource(t, database, library.ID, "flat", false)

	// The VR library rule applies when the file is scanned.
	vrFiles := scanVRFixtures(t, database, library.ID, vrSource.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840},
		vrFixture{path: "studio-mono-square.mp4", width: 4096, height: 4096},
		vrFixture{path: "flat-trailer.mp4", width: 3840, height: 2160})
	assertVRState(t, database, "VR library 2:1", vrFiles["something-sweet-8K.mp4"], "vr", "equirectangular_180",
		"side_by_side", "library")
	assertVRState(t, database, "VR library square", vrFiles["studio-mono-square.mp4"], "vr", "equirectangular_180",
		"mono", "library")
	assertVRState(t, database, "VR library 16:9", vrFiles["flat-trailer.mp4"], "flat", "rectilinear", "mono",
		"technical_default")

	flatFiles := scanVRFixtures(t, database, library.ID, flatSource.ID,
		vrFixture{path: "tagged-scene.mp4", width: 5760, height: 2880},
		vrFixture{path: "alias-tagged.mp4", width: 5760, height: 2880},
		vrFixture{path: "reviewed-flat.mp4", width: 5760, height: 2880},
		vrFixture{path: "probed-flat.mp4", width: 5760, height: 2880, probeProjection: "rectilinear"},
		vrFixture{path: "wide-movie.mp4", width: 4320, height: 2160})
	for path, scanned := range flatFiles {
		want := "technical_default"
		if path == "probed-flat.mp4" {
			want = "ffprobe"
		}
		assertVRState(t, database, "untagged "+path, scanned, "flat", "rectilinear", "mono", want)
	}

	// Tags arrive after the scan; linking a VR tag queues the scene, and the
	// drain applies the rule on its next pass.
	virtualReality := createVRTag(t, database, library.ID, "Virtual Reality")
	blonde := createVRTag(t, database, library.ID, "Blonde")
	setSceneTags(t, database, flatFiles["wide-movie.mp4"].sceneID, blonde.ID)
	assertVRState(t, database, "unrelated tag", flatFiles["wide-movie.mp4"], "flat", "rectilinear", "mono",
		"technical_default")
	setSceneTags(t, database, flatFiles["tagged-scene.mp4"].sceneID, blonde.ID, virtualReality.ID)
	assertVRState(t, database, "VR tag linked", flatFiles["tagged-scene.mp4"], "vr", "equirectangular_180",
		"side_by_side", "tag")
	if state := readVRState(t, database, flatFiles["tagged-scene.mp4"]); state.label != "VR 180" {
		t.Fatalf("VR tag left a flat label: %#v", state)
	}

	// Removing the tag takes the evidence away again.
	setSceneTags(t, database, flatFiles["tagged-scene.mp4"].sceneID, blonde.ID)
	assertVRState(t, database, "VR tag unlinked", flatFiles["tagged-scene.mp4"], "flat", "rectilinear", "mono",
		"technical_default")

	// A tag whose alias is a VR tag name counts.
	aliased := createVRTag(t, database, library.ID, "VR Porn")
	if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{EntityID: aliased.ID,
		Field: "aliases", Actor: "admin", ValueJSON: json.RawMessage(`["180°"]`)}); err != nil {
		t.Fatalf("set tag aliases: %v", err)
	}
	setSceneTags(t, database, flatFiles["alias-tagged.mp4"].sceneID, aliased.ID)
	assertVRState(t, database, "VR alias linked", flatFiles["alias-tagged.mp4"], "vr", "equirectangular_180",
		"side_by_side", "tag")

	// Reviewed and probed presentations never change.
	if err := database.ReviewCurrentProjectionEvidenceForTest(ctx, flatFiles["reviewed-flat.mp4"].presentationID, "accepted"); err != nil {
		t.Fatalf("review evidence: %v", err)
	}
	setSceneTags(t, database, flatFiles["reviewed-flat.mp4"].sceneID, virtualReality.ID)
	assertVRState(t, database, "reviewed", flatFiles["reviewed-flat.mp4"], "flat", "rectilinear", "mono",
		"technical_default")
	setSceneTags(t, database, flatFiles["probed-flat.mp4"].sceneID, virtualReality.ID)
	assertVRState(t, database, "probed", flatFiles["probed-flat.mp4"], "flat", "rectilinear", "mono", "ffprobe")

	// A VR tag in a VR library is stronger evidence for the same layout.
	setSceneTags(t, database, vrFiles["something-sweet-8K.mp4"].sceneID, virtualReality.ID)
	assertVRState(t, database, "tag and library", vrFiles["something-sweet-8K.mp4"], "vr", "equirectangular_180",
		"side_by_side", "tag_library")

	// The setting round-trips through the source update.
	updated, err := database.UpdateLibrarySource(ctx, vrSource.ID, storage.CreateLibrarySourceParams{
		Name: vrSource.Name, Kind: vrSource.Kind, Locator: vrSource.Locator, Enabled: true, VRLibrary: false})
	if err != nil || updated.VRLibrary {
		t.Fatalf("turn VR library off: %#v %v", updated, err)
	}
	if listed, err := database.ListLibrarySourcesByLibrary(ctx, library.ID); err != nil || len(listed) != 2 {
		t.Fatalf("list sources: %#v %v", listed, err)
	}
}

// startVRRun records an operational job for a run, as the job service does.
func startVRRun(t *testing.T, database *storage.Database, libraryID, mode, dryRunID string) string {
	t.Helper()
	request := `{"mode":"` + mode + `"}`
	if dryRunID != "" {
		request = `{"mode":"` + mode + `","dryRunJobId":"` + dryRunID + `"}`
	}
	job, _, err := database.CreateJob(context.Background(), storage.CreateJobParams{LibraryID: libraryID,
		Type: storage.JobTypeVRReclassification, IdempotencyKey: fmt.Sprintf("test-%d", time.Now().UnixNano()),
		MaxAttempts: 1, RequestJSON: json.RawMessage(request)})
	if err != nil {
		t.Fatalf("create run: %v", err)
	}
	return job.ID
}

// dryRunVR walks a dry run in batches of three and returns its job and
// final checkpoint.
func dryRunVR(t *testing.T, database *storage.Database, libraryID string) (string, storage.VRRunProgress) {
	t.Helper()
	jobID := startVRRun(t, database, libraryID, "dry_run", "")
	for batches := 0; ; batches++ {
		if batches > 100 {
			t.Fatal("dry run did not finish")
		}
		progress, err := database.ProposeVRReclassificationBatch(context.Background(), jobID, libraryID, 3)
		if err != nil {
			t.Fatalf("dry run batch: %v", err)
		}
		if progress.Done {
			return jobID, progress
		}
	}
}

// applyVR walks an apply of dryRunID in batches of three. Every batch
// resumes from the checkpoint the previous one committed, as a retried
// attempt does.
func applyVR(t *testing.T, database *storage.Database, libraryID, dryRunID string) storage.VRRunProgress {
	t.Helper()
	jobID := startVRRun(t, database, libraryID, "apply", dryRunID)
	for batches := 0; ; batches++ {
		if batches > 100 {
			t.Fatal("apply did not finish")
		}
		progress, err := database.ApplyVRReclassificationBatch(context.Background(), jobID, dryRunID, 3)
		if err != nil {
			t.Fatalf("apply batch: %v", err)
		}
		if batches == 0 && !progress.Done {
			saved, err := database.VRReclassificationProgress(context.Background(), jobID)
			if err != nil || saved.Cursor == "" || saved.Examined != progress.Examined {
				t.Fatalf("apply did not checkpoint its batch: %#v %v", saved, err)
			}
		}
		if progress.Done {
			return progress
		}
	}
}

// allVRProposals pages a run's proposals two at a time.
func allVRProposals(t *testing.T, database *storage.Database, jobID string) []storage.VRProposal {
	t.Helper()
	proposals := []storage.VRProposal{}
	cursor := ""
	for {
		page, next, err := database.ListVRProposals(context.Background(), jobID, "", cursor, 2)
		if err != nil {
			t.Fatalf("list proposals: %v", err)
		}
		proposals = append(proposals, page...)
		if next == "" {
			return proposals
		}
		cursor = next
	}
}

func snapshotVRStates(t *testing.T, database *storage.Database, files map[string]vrScanned) map[string]vrState {
	t.Helper()
	states := map[string]vrState{}
	for path, scanned := range files {
		states[path] = readVRState(t, database, scanned)
	}
	return states
}

func snapshotFingerprints(t *testing.T, database *storage.Database, files map[string]vrScanned) map[string][]storage.MediaFingerprint {
	t.Helper()
	fingerprints := map[string][]storage.MediaFingerprint{}
	for path, scanned := range files {
		values, err := database.ListMediaFingerprints(context.Background(), scanned.blobID)
		if err != nil || len(values) == 0 {
			t.Fatalf("read fingerprints of %s: %#v %v", path, values, err)
		}
		fingerprints[path] = values
	}
	return fingerprints
}

func setVRLibrary(t *testing.T, database *storage.Database, source storage.LibrarySource, on bool) {
	t.Helper()
	if _, err := database.UpdateLibrarySource(context.Background(), source.ID, storage.CreateLibrarySourceParams{
		Name: source.Name, Kind: source.Kind, Locator: source.Locator, Enabled: true, VRLibrary: on}); err != nil {
		t.Fatal(err)
	}
}

func TestVRReclassificationDryRunApplyAndIdempotency(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR backlog"})
	if err != nil {
		t.Fatal(err)
	}
	flatSource := createVRSource(t, database, library.ID, "flat", false)
	vrSource := createVRSource(t, database, library.ID, "scenes-v2", false)

	// Existing presentations scanned before the rules: tags already linked
	// under a name that is not yet a VR tag name, and a source not yet marked.
	flatFiles := scanVRFixtures(t, database, library.ID, flatSource.ID,
		vrFixture{path: "Studio_Title_LR_180.mp4", width: 5760, height: 2880},
		vrFixture{path: "Studio_Scene_MKX220.mp4", width: 5760, height: 2880},
		vrFixture{path: "tagged.mp4", width: 5760, height: 2880},
		vrFixture{path: "plain-wide.mp4", width: 4320, height: 2160})
	vrFiles := scanVRFixtures(t, database, library.ID, vrSource.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840},
		vrFixture{path: "square-mono.mp4", width: 4096, height: 4096},
		vrFixture{path: "broadcast.mp4", width: 3840, height: 2160},
		vrFixture{path: "probed-flat.mp4", width: 7680, height: 3840, probeProjection: "rectilinear"},
		vrFixture{path: "reviewed.mp4", width: 7680, height: 3840},
		vrFixture{path: "stash-imported.mp4", width: 7680, height: 3840})
	// The parser already knows the new words, so put the two filename cases
	// back to the flat default they had under the old detector.
	all := map[string]vrScanned{}
	for path, scanned := range flatFiles {
		all[path] = scanned
	}
	for path, scanned := range vrFiles {
		all[path] = scanned
	}
	for _, path := range []string{"Studio_Title_LR_180.mp4", "Studio_Scene_MKX220.mp4"} {
		resetToLegacyFlat(t, database, all[path])
	}
	// A graph the scanner adopted rather than created (a Stash import) is
	// never changed.
	if err := database.ExecForTest(ctx, `UPDATE scanner_renditions SET managed = ? WHERE presentation_id = ?`, false,
		all["stash-imported.mp4"].presentationID); err != nil {
		t.Fatal(err)
	}
	if count, err := database.CountUnmanagedScannerPresentations(ctx, library.ID); err != nil || count != 1 {
		t.Fatalf("unmanaged presentations = %d %v", count, err)
	}
	stashVR := createVRTag(t, database, library.ID, "VR")
	setSceneTags(t, database, all["tagged.mp4"].sceneID, stashVR.ID)
	if err := database.ReviewCurrentProjectionEvidenceForTest(ctx, all["reviewed.mp4"].presentationID, "accepted"); err != nil {
		t.Fatal(err)
	}
	for path, state := range snapshotVRStates(t, database, all) {
		if state.kind != "flat" {
			t.Fatalf("%s should start flat: %#v", path, state)
		}
	}
	database.SetVRTagNames([]string{"VR", "Virtual Reality"})
	setVRLibrary(t, database, vrSource, true)
	before := snapshotVRStates(t, database, all)
	fingerprints := snapshotFingerprints(t, database, all)

	// A dry run stores every change it would make and changes nothing.
	dryRunID, dryRun := dryRunVR(t, database, library.ID)
	wantRules := map[string]int64{"filename": 2, "tag": 1, "library": 2}
	if !reflect.DeepEqual(dryRun.ByRule, wantRules) || dryRun.Changed != 5 || dryRun.Examined != 9 {
		t.Fatalf("dry run = %#v, want rules %v", dryRun, wantRules)
	}
	wantSkipped := map[string]int64{"no_vr_evidence": 1, "evidence_without_vr_frame": 1, "probed": 1, "reviewed": 1}
	if !reflect.DeepEqual(dryRun.Skipped, wantSkipped) {
		t.Fatalf("dry run skipped = %v, want %v", dryRun.Skipped, wantSkipped)
	}
	proposals := allVRProposals(t, database, dryRunID)
	if len(proposals) != 5 {
		t.Fatalf("proposals = %d, want 5", len(proposals))
	}
	for _, proposal := range proposals {
		if proposal.RelativePath == "" || proposal.SourceID == "" || proposal.SceneID == "" ||
			proposal.FromKind != "flat" || proposal.FromOrigin != "technical_default" || proposal.ToKind != "vr" ||
			proposal.ToOrigin != proposal.Rule || proposal.Width == 0 {
			t.Fatalf("proposal is incomplete: %#v", proposal)
		}
		if proposal.RelativePath == "Studio_Scene_MKX220.mp4" && (proposal.ToProjection != "fisheye_220" ||
			proposal.ToLensProfile != "MKX220" || proposal.ToStereoLayout != "side_by_side") {
			t.Fatalf("fisheye lens proposal = %#v", proposal)
		}
	}
	if samples, err := database.VRProposalSamples(ctx, dryRunID, 1); err != nil || len(samples) != 3 {
		t.Fatalf("one sample per rule = %d %v", len(samples), err)
	}
	if after := snapshotVRStates(t, database, all); !reflect.DeepEqual(after, before) {
		t.Fatalf("dry run changed presentations:\n%v\n%v", before, after)
	}

	// The apply is bound to what the dry run showed: new evidence after it
	// (the flat source becomes a VR library, which would make plain-wide VR)
	// changes nothing the report did not show, a proposal whose presentation
	// was reviewed meanwhile is skipped, and so is one whose rule would now
	// decide differently (tagged.mp4 is now a tag in a VR library).
	setVRLibrary(t, database, flatSource, true)
	if err := database.ReviewCurrentProjectionEvidenceForTest(ctx, all["something-sweet-8K.mp4"].presentationID, "rejected"); err != nil {
		t.Fatal(err)
	}
	applied := applyVR(t, database, library.ID, dryRunID)
	if !reflect.DeepEqual(applied.ByRule, map[string]int64{"filename": 2, "library": 1}) ||
		!reflect.DeepEqual(applied.Skipped, map[string]int64{"reviewed": 1, "evidence_changed": 1}) ||
		applied.Examined != 5 {
		t.Fatalf("apply = %#v", applied)
	}
	assertVRState(t, database, "filename", all["Studio_Title_LR_180.mp4"], "vr", "equirectangular_180",
		"side_by_side", "filename")
	assertVRState(t, database, "fisheye", all["Studio_Scene_MKX220.mp4"], "vr", "fisheye_220", "side_by_side",
		"filename")
	if state := readVRState(t, database, all["Studio_Scene_MKX220.mp4"]); state.lens != "MKX220" ||
		state.horizontalFOV != 220 {
		t.Fatalf("fisheye lens was not recorded: %#v", state)
	}
	assertVRState(t, database, "tag rule changed", all["tagged.mp4"], "flat", "rectilinear", "mono",
		"technical_default")
	assertVRState(t, database, "reviewed after the dry run", all["something-sweet-8K.mp4"], "flat", "rectilinear",
		"mono", "technical_default")
	assertVRState(t, database, "library square", all["square-mono.mp4"], "vr", "equirectangular_180", "mono",
		"library")
	assertVRState(t, database, "not proposed", all["plain-wide.mp4"], "flat", "rectilinear", "mono", "technical_default")
	assertVRState(t, database, "16:9", all["broadcast.mp4"], "flat", "rectilinear", "mono", "technical_default")
	assertVRState(t, database, "probed", all["probed-flat.mp4"], "flat", "rectilinear", "mono", "ffprobe")
	assertVRState(t, database, "reviewed", all["reviewed.mp4"], "flat", "rectilinear", "mono", "technical_default")
	assertVRState(t, database, "unmanaged", all["stash-imported.mp4"], "flat", "rectilinear", "mono", "technical_default")
	for path, status := range map[string]string{"reviewed.mp4": "accepted", "something-sweet-8K.mp4": "rejected"} {
		if evidence, err := database.GetProjectionEvidence(ctx, all[path].presentationID); err != nil ||
			evidence.ReviewStatus != status {
			t.Fatalf("review of %s was lost: %#v %v", path, evidence, err)
		}
	}
	if after := snapshotFingerprints(t, database, all); !reflect.DeepEqual(after, fingerprints) {
		t.Fatalf("fingerprints changed:\n%v\n%v", fingerprints, after)
	}

	// Applying the same dry run again changes nothing.
	again := applyVR(t, database, library.ID, dryRunID)
	if again.Changed != 0 || !reflect.DeepEqual(again.Skipped,
		map[string]int64{"already_applied": 3, "evidence_changed": 1, "reviewed": 1}) {
		t.Fatalf("second apply = %#v", again)
	}

	// Turning both VR libraries off takes their evidence away on the next run;
	// tagged.mp4, skipped above, is proposed again for its tag alone.
	setVRLibrary(t, database, flatSource, false)
	setVRLibrary(t, database, vrSource, false)
	revertID, revert := dryRunVR(t, database, library.ID)
	if !reflect.DeepEqual(revert.ByRule, map[string]int64{"revert_flat": 1, "tag": 1}) {
		t.Fatalf("revert dry run = %#v", revert)
	}
	if reverted := applyVR(t, database, library.ID, revertID); reverted.Changed != 2 {
		t.Fatalf("revert apply = %#v", reverted)
	}
	assertVRState(t, database, "reverted", all["square-mono.mp4"], "flat", "rectilinear", "mono", "technical_default")
	if after := snapshotFingerprints(t, database, all); !reflect.DeepEqual(after, fingerprints) {
		t.Fatal("fingerprints changed after revert")
	}
}

// resetToLegacyFlat stores a presentation as the old detector left it: flat,
// with the technical default as evidence.
func resetToLegacyFlat(t *testing.T, database *storage.Database, scanned vrScanned) {
	t.Helper()
	if err := database.ExecForTest(context.Background(), `UPDATE presentations SET kind = 'flat',
		projection = 'rectilinear', horizontal_fov = 0, vertical_fov = 0, stereo_layout = 'mono',
		eye_order = 'not_applicable', flat_view_mode = 'native', lens_profile = '' WHERE id = ?`,
		scanned.presentationID); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(context.Background(), `UPDATE projection_evidence SET value = 'rectilinear',
		origin = 'technical_default', confidence = 0.3 WHERE presentation_id = ?`, scanned.presentationID); err != nil {
		t.Fatal(err)
	}
	if err := database.ExecForTest(context.Background(), `UPDATE renditions SET label = '8K' WHERE id = ?`,
		scanned.renditionID); err != nil {
		t.Fatal(err)
	}
}

// An apply leaves an active playback session as it is: the session keeps the
// layout it was planned with, and new sessions read the new one.
func TestVRReclassificationKeepsActivePlaybackSessions(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR playback"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	files := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})
	scanned := files["something-sweet-8K.mp4"]
	session, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{LibraryID: library.ID,
		SceneID: scanned.sceneID, EditionID: scanned.editionID, PresentationID: scanned.presentationID,
		RenditionID: scanned.renditionID, BlobID: scanned.blobID, SelectedLocationID: scanned.locationID,
		Intent: "direct", ViewMode: "flat", Projection: "rectilinear", StereoLayout: "mono", Executor: "direct",
		CapabilityKey: "test", OwnerSubjectDigest: strings.Repeat("a", 64), Lifetime: time.Hour})
	if err != nil {
		t.Fatalf("create playback session: %v", err)
	}
	setVRLibrary(t, database, source, true)
	dryRunID, _ := dryRunVR(t, database, library.ID)
	if applied := applyVR(t, database, library.ID, dryRunID); applied.ByRule["library"] != 1 {
		t.Fatalf("apply = %#v", applied)
	}
	kept, err := database.GetPlaybackSession(ctx, session.ID, "", true)
	if err != nil {
		t.Fatalf("playback session was lost: %v", err)
	}
	if kept.Status != session.Status || kept.Status == "revoked" || kept.Projection != "rectilinear" ||
		kept.StereoLayout != "mono" {
		t.Fatalf("playback session changed: %#v", kept)
	}
	assertVRState(t, database, "after apply", scanned, "vr", "equirectangular_180", "side_by_side", "library")
}

// A review of a presentation an apply is changing waits for the apply (both
// are VR layout writers) and is then refused: the projection's revision
// changed, so the review never approves a layout the reviewer did not see.
func TestVRReviewDuringAnApplyWaitsAndIsRefused(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR review race"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})["something-sweet-8K.mp4"]
	resetToLegacyFlat(t, database, scanned)
	dryRunID, _ := dryRunVR(t, database, library.ID)
	seen, err := database.CurrentProjectionExpectationForTest(ctx, scanned.presentationID)
	if err != nil {
		t.Fatal(err)
	}
	var review <-chan error
	early := false
	restore := storage.SetVRChangeBeforeLockForTest(func(presentationID string) {
		if presentationID != scanned.presentationID || review != nil {
			return
		}
		review = background(func() error {
			return database.ReviewProjectionEvidence(ctx, presentationID, "rejected", seen)
		})
		_, early = within(review, 500*time.Millisecond)
	})
	defer restore()
	applied := applyVR(t, database, library.ID, dryRunID)
	if review == nil || early || applied.Changed != 1 {
		t.Fatalf("apply = %#v (review started %t, finished before the apply %t)", applied, review != nil, early)
	}
	if err, finished := within(review, 30*time.Second); !finished || !errors.Is(err, storage.ErrProjectionEvidenceChanged) {
		t.Fatalf("review after the apply finished %t: %v", finished, err)
	}
	assertVRState(t, database, "applied", scanned, "vr", "equirectangular_180", "side_by_side", "library")
	if evidence, err := database.GetProjectionEvidence(ctx, scanned.presentationID); err != nil ||
		evidence.ReviewStatus != "pending" {
		t.Fatalf("the stale review was recorded: %#v %v", evidence, err)
	}
}

// A scan that stores probed evidence after the dry run, and while an apply
// is deciding, wins: the apply re-checks the evidence origin under the lock.
func TestVRApplyYieldsToProbedEvidenceCommittedMeanwhile(t *testing.T) {
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR scan race"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})["something-sweet-8K.mp4"]
	resetToLegacyFlat(t, database, scanned)
	dryRunID, dryRun := dryRunVR(t, database, library.ID)
	if dryRun.ByRule["library"] != 1 {
		t.Fatalf("dry run = %#v", dryRun)
	}
	probed := false
	restore := storage.SetVRChangeBeforeLockForTest(func(presentationID string) {
		if probed {
			return
		}
		probed = true
		if err := database.ExecForTest(ctx, `UPDATE projection_evidence SET origin = 'ffprobe', value = 'rectilinear',
			confidence = 0.98 WHERE presentation_id = ?`, presentationID); err != nil {
			t.Errorf("store probed evidence meanwhile: %v", err)
		}
	})
	defer restore()
	applied := applyVR(t, database, library.ID, dryRunID)
	if applied.Changed != 0 || applied.Skipped["evidence_changed"] != 1 {
		t.Fatalf("apply over probed evidence = %#v", applied)
	}
	assertVRState(t, database, "probed meanwhile", scanned, "flat", "rectilinear", "mono", "ffprobe")
}

// A refresh of a reviewed presentation (a path scan, or a changed file)
// keeps the reviewed layout and the review, even with VR library evidence.
func TestVRRefreshKeepsAReviewedPresentation(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR refresh"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "something-sweet-8K.mp4", width: 7680, height: 3840})["something-sweet-8K.mp4"]
	if err := database.ReviewCurrentProjectionEvidenceForTest(ctx, scanned.presentationID, "accepted"); err != nil {
		t.Fatal(err)
	}
	setVRLibrary(t, database, source, true)
	// Inspect the same bytes again: completing it refreshes the managed
	// rendition, as a path scan does.
	if err := database.ExecForTest(ctx, `UPDATE media_inspections SET status = 'pending' WHERE blob_id = ?`,
		scanned.blobID); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 600_000, VideoCodec: "hevc", Width: 7680, Height: 3840,
		Audio: []storage.AudioStream{{Codec: "aac", Channels: 2}}}); err != nil {
		t.Fatal(err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "refreshed", scanned, "flat", "rectilinear", "mono", "technical_default")
	if evidence, err := database.GetProjectionEvidence(ctx, scanned.presentationID); err != nil ||
		evidence.ReviewStatus != "accepted" {
		t.Fatalf("the refresh reset the review: %#v %v", evidence, err)
	}
}

// Merging a tag into a VR tag, and unmerging it, re-evaluates the scenes
// the merge moved.
func TestVRTagMergeAndUnmergeReevaluateScenes(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR merge"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "flat", false)
	scanned := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "oculus-tagged.mp4", width: 5760, height: 2880})["oculus-tagged.mp4"]
	oculus := createVRTag(t, database, library.ID, "Oculus Exclusive")
	virtualReality := createVRTag(t, database, library.ID, "Virtual Reality")
	setSceneTags(t, database, scanned.sceneID, oculus.ID)
	assertVRState(t, database, "before merge", scanned, "flat", "rectilinear", "mono", "technical_default")
	if _, err := database.MergeCatalogEntities(ctx, virtualReality.ID, oculus.ID, "same tag"); err != nil {
		t.Fatalf("merge tags: %v", err)
	}
	// The merge queues its scenes; they change only after it committed.
	assertVRState(t, database, "merged, not yet re-evaluated", scanned, "flat", "rectilinear", "mono",
		"technical_default")
	drainVRQueue(t, database)
	assertVRState(t, database, "after merge", scanned, "vr", "equirectangular_180", "side_by_side", "tag")
	if _, err := database.UnmergeCatalogEntity(ctx, virtualReality.ID); err != nil {
		t.Fatalf("unmerge tags: %v", err)
	}
	drainVRQueue(t, database)
	assertVRState(t, database, "after unmerge", scanned, "flat", "rectilinear", "mono", "technical_default")
}

// drainVRQueue re-evaluates every queued scene, as the job service's
// recovery pass does.
func drainVRQueue(t *testing.T, database *storage.Database) {
	t.Helper()
	for {
		taken, err := database.ReevaluateQueuedVRScenes(context.Background(), storage.MaxVRReevaluationBatch)
		if err != nil {
			t.Fatalf("re-evaluate queued scenes: %v", err)
		}
		if taken == 0 {
			return
		}
	}
}
