package storage_test

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

func TestInspectionReconciliationRecognizesLegacyOculus180Filename(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name, path, probeProjection, probeStereo string
		kind, projection, stereo, origin         string
		rediscover                               bool
	}{
		{name: "reported filename", path: "BaDuckVR_Tilda_Bello_oculus_180.mp4", kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", origin: "filename"},
		{name: "existing unreviewed default", path: "BaDuckVR_Tilda_Bello_oculus_180.mp4", kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", origin: "filename", rediscover: true},
		{name: "delimited tokens", path: "Scene.OCULUS-180.mp4", kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", origin: "filename"},
		{name: "generic spherical probe", path: "Scene_oculus_180.mp4", probeProjection: "equirectangular", kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", origin: "ffprobe_filename"},
		{name: "embedded packing", path: "Scene_oculus_180.mp4", probeStereo: "left_right", kind: "vr", projection: "equirectangular_180", stereo: "side_by_side", origin: "filename"},
		{name: "explicit mono wins", path: "Scene_oculus_180.mp4", probeStereo: "mono", kind: "vr", projection: "equirectangular_180", stereo: "mono", origin: "filename"},
		{name: "explicit flat wins", path: "Scene_oculus_180.mp4", probeProjection: "rectilinear", kind: "flat", projection: "rectilinear", stereo: "mono", origin: "ffprobe"},
		{name: "bare number", path: "Scene_180.mp4", kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default"},
		{name: "longer number", path: "Scene_oculus_1800.mp4", kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default"},
		{name: "longer word", path: "Scene_notoculus_180.mp4", kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default"},
		{name: "directory hint only", path: "oculus_180/Scene.mp4", kind: "flat", projection: "rectilinear", stereo: "mono", origin: "technical_default"},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			database := openReconciliationDatabase(t)
			ctx := context.Background()
			library := createReconciliationLibrary(t, database, "Legacy VR")
			source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
			initialPath := test.path
			if test.rediscover {
				initialPath = "plain-copy.mp4"
			}
			observeReconciliationFile(t, database, library.ID, source.ID, initialPath, strings.Repeat("a", 64), 42)
			work, err := database.ClaimPendingInspection(ctx)
			if err != nil {
				t.Fatalf("claim inspection: %v", err)
			}
			if err := database.CompleteInspection(ctx, storage.InspectionResult{
				BlobID: work.BlobID, Container: "mp4", DurationMS: 960827, VideoCodec: "h264",
				Width: 3840, Height: 2160, Projection: test.probeProjection, StereoMode: test.probeStereo,
				Audio: []storage.AudioStream{{Codec: "aac", Channels: 2}},
			}); err != nil {
				t.Fatalf("complete inspection: %v", err)
			}
			if test.rediscover {
				observeReconciliationFile(t, database, library.ID, source.ID, test.path, strings.Repeat("a", 64), 42)
				// The rescan queues the scene; the VR re-evaluation drain
				// decides its layout.
				drainVRQueue(t, database)
			}
			scenes, err := database.ListScenes(ctx, library.ID)
			if err != nil || len(scenes) != 1 {
				t.Fatalf("read scene: %v %v", scenes, err)
			}
			graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
			if err != nil {
				t.Fatalf("read canonical graph: %v", err)
			}
			presentation := graph.Editions[0].Presentations[0].Presentation
			if presentation.Kind != test.kind || presentation.Projection != test.projection || presentation.StereoLayout != test.stereo {
				t.Fatalf("wrong canonical format: %#v", presentation)
			}
			wantOrder := "not_applicable"
			if test.stereo == "side_by_side" {
				wantOrder = "left_first"
			}
			if presentation.EyeOrder != wantOrder {
				t.Fatalf("unplayable canonical eye order: got %q, want %q", presentation.EyeOrder, wantOrder)
			}
			if test.stereo == "side_by_side" && (presentation.Rendering.LeftEyeRegion.U != 0 || presentation.Rendering.LeftEyeRegion.Width != 0.5 || presentation.Rendering.RightEyeRegion.U != 0.5 || presentation.Rendering.RightEyeRegion.Width != 0.5) {
				t.Fatalf("stereo eyes are not separated: %#v", presentation.Rendering)
			}
			if test.kind == "vr" && (presentation.HorizontalFOV != 180 || presentation.VerticalFOV != 180) {
				t.Fatalf("wrong VR180 angular bounds: %#v", presentation)
			}
			evidence, err := database.GetProjectionEvidence(ctx, presentation.ID)
			if err != nil || evidence.Origin != test.origin || evidence.ReviewStatus != "pending" {
				t.Fatalf("wrong format provenance: %#v %v", evidence, err)
			}
		})
	}
}

func TestInspectionReconciliationConvergesReplicasAndLocationLifecycle(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Replica Catalog")
	primary := createReconciliationSource(t, database, library.ID, "Primary", filepath.Join(t.TempDir(), "primary"))
	archive := createReconciliationSource(t, database, library.ID, "Archive", filepath.Join(t.TempDir(), "archive"))
	digest := strings.Repeat("a", 64)

	observeReconciliationFile(t, database, library.ID, primary.ID, "Studio-123_VR180_SBS_4K.mp4", digest, 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim first inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: work.BlobID, Container: "mp4", DurationMS: 60_000, VideoCodec: "hevc",
		SubtitleCodec: "subrip", HDRFormat: "hdr10", BitDepth: 10, Width: 3840, Height: 1920,
		Audio: []storage.AudioStream{{Codec: "aac", Channels: 2}},
	}); err != nil {
		t.Fatalf("complete first inspection: %v", err)
	}

	observeReconciliationFile(t, database, library.ID, archive.ID, "replica.mp4", digest, 42)
	observeReconciliationFile(t, database, library.ID, archive.ID, "replica.mp4", digest, 42)
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("exact replicas created duplicate logical scenes: %#v, %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatalf("read reconciled graph: %v", err)
	}
	presentation := graph.Editions[0].Presentations[0]
	rendered := presentation.Renditions[0].Rendition
	if presentation.Presentation.Kind != "vr" || presentation.Presentation.Projection != "equirectangular_180" ||
		len(presentation.Renditions) != 1 || countAvailableLocations(presentation.Renditions[0].Availability.AvailableLocations) != 2 ||
		rendered.SubtitleCodec != "subrip" || rendered.HDRFormat != "hdr10" || rendered.BitDepth != 10 {
		t.Fatalf("inspection did not produce one VR rendition with two locations: %#v", graph)
	}
	transcoded, job, created, err := database.RequestTranscodedRendition(ctx, library.ID, "rendition-sdr-v1",
		storage.TranscodedRenditionParameters{RenditionID: rendered.ID, Client: transcode.Client{
			Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
			SubtitleFormats: []string{"webvtt"}, MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 8_000_000,
			AllowTranscode: true}})
	if err != nil || !created || transcoded.Type != "transcoded_rendition" || transcoded.JobID != job.ID {
		t.Fatalf("request durable generated rendition: %#v %#v created=%t err=%v", transcoded, job, created, err)
	}
	var transcodeIdentity map[string]any
	if json.Unmarshal(transcoded.Parameters, &transcodeIdentity) != nil || transcodeIdentity["derived2D"] != true {
		t.Fatalf("VR-in-2D conversion was not retained in generated rendition identity: %s", transcoded.Parameters)
	}
	again, againJob, created, err := database.RequestTranscodedRendition(ctx, library.ID, "rendition-sdr-v2",
		storage.TranscodedRenditionParameters{RenditionID: rendered.ID, Client: transcode.Client{
			Containers: []string{"mp4"}, VideoCodecs: []string{"h264"}, AudioCodecs: []string{"aac"},
			SubtitleFormats: []string{"webvtt"}, MaxWidth: 1920, MaxHeight: 1080, MaxBitrate: 8_000_000,
			AllowTranscode: true}})
	if err != nil || created || again.ID != transcoded.ID || againJob.ID != job.ID {
		t.Fatalf("generated rendition identity was not durable: %#v %#v created=%t err=%v", again, againJob, created, err)
	}
	evidence, err := database.GetProjectionEvidence(ctx, presentation.Presentation.ID)
	if err != nil || evidence.Origin != "filename" || evidence.ReviewStatus != "pending" || evidence.Confidence <= 0 {
		t.Fatalf("projection inference is not reviewable evidence: %#v, %v", evidence, err)
	}
	if err := database.ReviewCurrentProjectionEvidenceForTest(ctx, presentation.Presentation.ID, "accepted"); err != nil {
		t.Fatalf("accept projection evidence: %v", err)
	}
	observeReconciliationFile(t, database, library.ID, archive.ID, "another-plain-copy.mp4", digest, 42)
	graph, err = database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || graph.Editions[0].Presentations[0].Presentation.Projection != "equirectangular_180" {
		t.Fatalf("plain replica downgraded filename projection: %#v, %v", graph, err)
	}
	evidence, err = database.GetProjectionEvidence(ctx, presentation.Presentation.ID)
	if err != nil || evidence.ReviewStatus != "accepted" || evidence.Origin != "filename" {
		t.Fatalf("ordinary replica scan erased projection review: %#v, %v", evidence, err)
	}

	observeReconciliationFile(t, database, library.ID, primary.ID, "renamed/Studio-123_VR180_SBS_4K.mp4", digest, 42)
	completeEmptyReconciliationScan(t, database, library.ID, primary.ID)
	graph, err = database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || countAvailableLocations(graph.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations) != 1 {
		t.Fatalf("missing replica changed logical identity or remaining availability: %#v, %v", graph, err)
	}
	observeReconciliationFile(t, database, library.ID, primary.ID, "restored.mp4", digest, 42)
	graph, err = database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || countAvailableLocations(graph.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations) != 2 {
		t.Fatalf("restored replica did not recover availability: %#v, %v", graph, err)
	}
}

func TestInspectionReconciliationUsesParsedCanonicalTitleForNewManagedScene(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Parsed Catalog")
	source := createReconciliationSource(t, database, library.ID, "Samples", t.TempDir())
	acceptedAt := time.Now().UTC()
	for _, provider := range []storage.CreateMetadataProviderParams{
		{LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://stashdb.org/graphql", AllowedFields: []string{"external_alias", "title"}},
		{LibraryID: library.ID, Key: "theporndb", Name: "ThePornDB", Version: "stash-box-v1",
			Adapter: storage.MetadataProviderAdapterStashBox, ContentProfile: storage.MetadataContentProfileAdult,
			Endpoint: "https://theporndb.net/graphql", AllowedFields: []string{"external_alias", "title"}},
		{LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "tmdb-v3",
			Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
			Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name"},
			TermsAcceptedAt: &acceptedAt},
	} {
		if _, err := database.CreateMetadataProviderWithCredential(ctx, provider, "nonce", "ciphertext", "operator", true); err != nil {
			t.Fatalf("connect metadata provider %s: %v", provider.Key, err)
		}
	}

	observeReconciliationFile(t, database, library.ID, source.ID, "Big Buck Bunny 720p 30s.mp4",
		strings.Repeat("f", 64), 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim sample inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1280, Height: 720, DurationMS: 30_000}); err != nil {
		t.Fatalf("complete sample inspection: %v", err)
	}

	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 || scenes[0].Title != "Big Buck Bunny" {
		t.Fatalf("scanner canonical title = %#v, %v", scenes, err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 100)
	// Only the two stash-box connections may discover an unclassified title.
	if err != nil || len(targets) != 2 {
		t.Fatalf("new scanner scene metadata discovery targets = %#v, %v", targets, err)
	}
	for _, target := range targets {
		if target.EntityID != scenes[0].ID || target.Purpose != "discovery" {
			t.Fatalf("unexpected scanner metadata discovery target: %#v", target)
		}
		if err := database.MarkMetadataProviderRefreshScheduled(ctx, target, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		target.DueAt = time.Now().UTC().Add(time.Hour)
		if err := database.DeferMetadataProviderRefresh(ctx, target); err != nil {
			t.Fatal(err)
		}
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Minute), 100); err != nil || len(due) != 0 {
		t.Fatalf("throttled discovery ran before retry deadline: %+v %v", due, err)
	}
	if due, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(2*time.Hour), 100); err != nil || len(due) != 2 {
		t.Fatalf("throttled one-shot discovery was lost: %+v %v", due, err)
	}
}

func TestInspectionReconciliationRepairsUntouchedManagedTitleAfterParserImprovement(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Parser repair")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	digest := strings.Repeat("7", 64)

	observeReconciliationFile(t, database, library.ID, source.ID, "WEBDL-2160p]-XTR.mp4", digest, 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim legacy title inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 3840, Height: 2160, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete legacy title inspection: %v", err)
	}

	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 || scenes[0].Title != "WEBDL" {
		t.Fatalf("legacy managed title = %#v, %v", scenes, err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID,
		"Umbra Films - 2017-09-28 - Scent of Pines - [WEBDL-2160p]-XTR.mp4", digest, 42)

	scenes, err = database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 || scenes[0].Title != "Scent of Pines" {
		t.Fatalf("repaired managed title = %#v, %v", scenes, err)
	}
}

func TestScanPreservesProviderTitleOnUntouchedManagedScene(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Provider title scan")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	digest := strings.Repeat("9", 64)
	path := "Studio/2025/file-derived-title-180_180x180_3dh_LR.mp4"
	observeReconciliationFile(t, database, library.ID, source.ID, path, digest, 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "hevc", Width: 7200, Height: 3600}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("managed scene: %#v, %v", scenes, err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "stashdb", Name: "StashDB", Version: "1",
		AllowedFields: []string{"title"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := database.AccumulateSceneMetadataClaims(ctx, provider.ID, scenes[0].ID,
		[]storage.ProviderMetadataClaim{{Field: "title", ValueJSON: json.RawMessage(`"Provider title"`),
			EvidenceJSON: json.RawMessage(`{"match":"id"}`), Confidence: 1, Authority: 50,
			ObservedAt: time.Now().UTC()}}); err != nil {
		t.Fatal(err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID,
		"Studio/2025/another-file-derived-title.mp4", digest, 42)
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil || graph.Scene.Title != "Provider title" {
		t.Fatalf("scan replaced provider title: %#v, %v", graph.Scene, err)
	}
}

func TestInspectionReconciliationPreservesEditedManagedTitleAfterParserImprovement(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Parser manual title")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	digest := strings.Repeat("8", 64)

	observeReconciliationFile(t, database, library.ID, source.ID, "WEBDL-2160p]-XTR.mp4", digest, 42)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim legacy title inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 3840, Height: 2160, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete legacy title inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("legacy managed scene = %#v, %v", scenes, err)
	}
	if _, err := database.UpdateScene(ctx, scenes[0].ID, storage.UpdateSceneParams{Title: "Manual title"}); err != nil {
		t.Fatalf("edit managed scene title: %v", err)
	}

	observeReconciliationFile(t, database, library.ID, source.ID,
		"Umbra Films - 2017-09-28 - Scent of Pines - [WEBDL-2160p]-XTR.mp4", digest, 42)
	scenes, err = database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 || scenes[0].Title != "Manual title" {
		t.Fatalf("edited managed title = %#v, %v", scenes, err)
	}
}

func TestInspectionFailuresRetryWithoutAnotherScanBeforeBecomingTerminal(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Inspection retry")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "retry.mp4", strings.Repeat("9", 64), 20)

	for attempt := int64(1); attempt <= storage.AutomaticInspectionAttemptLimit; attempt++ {
		work, err := database.ClaimPendingInspection(ctx)
		if err != nil {
			t.Fatalf("claim inspection attempt %d: %v", attempt, err)
		}
		if err := database.FailInspection(ctx, work.BlobID, "temporary_probe_failure", "temporary failure"); err != nil {
			t.Fatalf("fail inspection attempt %d: %v", attempt, err)
		}
	}
	if _, err := database.ClaimPendingInspection(ctx); !errors.Is(err, storage.ErrInspectionNotFound) {
		t.Fatalf("inspection should stop after bounded retries, got %v", err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 || locations[0].Inspection.Status != storage.InspectionFailed ||
		locations[0].Inspection.AttemptCount != storage.AutomaticInspectionAttemptLimit {
		t.Fatalf("terminal inspection state = %#v, %v", locations, err)
	}
}

func TestConnectedProviderSearchesExistingScannerScenesWhenAsked(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Late metadata provider")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Existing Scene.mp4", strings.Repeat("8", 64), 20)
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim existing scene inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080, DurationMS: 60_000}); err != nil {
		t.Fatalf("complete existing scene inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("existing scenes = %#v, %v", scenes, err)
	}
	acceptedAt := time.Now().UTC()
	provider, err := database.CreateMetadataProviderWithCredential(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "tmdb", Name: "TMDB", Version: "tmdb-v3",
		Adapter: storage.MetadataProviderAdapterTMDB, ContentProfile: storage.MetadataContentProfileGeneral,
		Endpoint: "https://api.themoviedb.org/3", AllowedFields: []string{"external_alias", "name"},
		RequestBudget: 25, TermsAcceptedAt: &acceptedAt}, "nonce", "ciphertext", "operator", true)
	if err != nil {
		t.Fatalf("connect provider after scan: %v", err)
	}
	film := "film"
	if _, err := database.UpdateScene(ctx, scenes[0].ID, storage.UpdateSceneParams{Title: scenes[0].Title, Actor: "operator", ContentTypeOverride: &film}); err != nil {
		t.Fatal(err)
	}
	// Connecting searches no existing scene until the operator asks.
	if targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second),
		100); err != nil || len(targets) != 0 {
		t.Fatalf("connecting searched existing scenes unasked: %#v, %v", targets, err)
	}
	if queued, err := database.QueueMetadataProviderDiscovery(ctx, provider.ID, "operator"); err != nil || !queued {
		t.Fatalf("search existing scenes = %v, %v", queued, err)
	}
	targets, err := database.ListDueMetadataProviderRefreshTargets(ctx, time.Now().UTC().Add(time.Second), 100)
	if err != nil || len(targets) != 1 || targets[0].ProviderID != provider.ID ||
		targets[0].EntityID != scenes[0].ID || targets[0].Purpose != "discovery" {
		t.Fatalf("late provider discovery targets = %#v, %v", targets, err)
	}
}

func TestInspectionReconciliationTransfersSingleModifiedLocationWithoutChangingScene(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Modified Catalog")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())

	observeReconciliationFile(t, database, library.ID, source.ID, "Feature.mp4", strings.Repeat("b", 64), 20)
	firstWork, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim initial inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: firstWork.BlobID, Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080,
		DurationMS: 60_000,
	}); err != nil {
		t.Fatalf("complete initial inspection: %v", err)
	}
	before, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(before) != 1 {
		t.Fatalf("initial catalog scene: %#v, %v", before, err)
	}
	initialGraph, err := database.GetCanonicalSceneGraph(ctx, before[0].ID)
	if err != nil {
		t.Fatalf("read initial managed graph: %v", err)
	}
	initialRendition := initialGraph.Editions[0].Presentations[0].Renditions[0].Rendition
	marker, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{SceneID: before[0].ID,
		Title: "Near original ending", StartMS: 58_000, EditionTimings: []storage.SceneMarkerEditionTiming{{
			EditionID: initialGraph.Editions[0].Edition.ID, StartMS: 58_000}}})
	if err != nil {
		t.Fatalf("create marker before timeline shrink: %v", err)
	}
	markerRecipe, err := database.ResolveArtworkRecipe(ctx, library.ID, storage.ArtworkTargetMarker, marker.ID, "marker")
	if err != nil {
		t.Fatalf("resolve marker artwork before timeline shrink: %v", err)
	}
	markerAsset, markerJob, _, err := database.RequestThumbnail(ctx, library.ID, markerRecipe.BlobID,
		"marker-before-timeline-shrink", storage.ThumbnailParameters{Width: markerRecipe.Width, Height: markerRecipe.Height,
			TimestampMS: markerRecipe.TimestampMS, RecipeVersion: markerRecipe.Version})
	if err != nil {
		t.Fatalf("request marker artwork before timeline shrink: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, markerAsset.ID, markerJob.ID); err != nil {
		t.Fatalf("claim marker artwork before timeline shrink: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, markerAsset.ID, markerJob.ID, "software", "software:marker"); err != nil {
		t.Fatalf("start marker artwork before timeline shrink: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, markerAsset.ID, markerJob.ID, markerAsset.ID+".jpg",
		strings.Repeat("a", 64), 10); err != nil {
		t.Fatalf("complete marker artwork before timeline shrink: %v", err)
	}
	if _, err := database.BindArtwork(ctx, markerRecipe, markerAsset.ID, "automatic"); err != nil {
		t.Fatalf("bind marker artwork before timeline shrink: %v", err)
	}
	seekAsset, seekJob, _, err := database.RequestSeekAsset(ctx, library.ID, firstWork.BlobID, "timeline-before-update",
		storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap, RenditionID: initialRendition.ID})
	if err != nil {
		t.Fatalf("request initial timeline asset: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, seekAsset.ID, seekJob.ID); err != nil {
		t.Fatalf("claim initial timeline asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, seekAsset.ID, seekJob.ID, "software", "software:heatmap"); err != nil {
		t.Fatalf("start initial timeline asset: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, seekAsset.ID, seekJob.ID, seekAsset.ID+".json", strings.Repeat("e", 64), 10); err != nil {
		t.Fatalf("complete initial timeline asset: %v", err)
	}

	observeReconciliationFile(t, database, library.ID, source.ID, "Feature.mp4", strings.Repeat("c", 64), 21)
	modifiedWork, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim modified inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: modifiedWork.BlobID, Container: "mkv", VideoCodec: "hevc", Width: 3840, Height: 2160,
		DurationMS: 55_000,
	}); err != nil {
		t.Fatalf("complete modified inspection: %v", err)
	}
	after, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(after) != 1 || after[0].ID != before[0].ID {
		t.Fatalf("single-location modification invented a scene: before=%#v after=%#v err=%v", before, after, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, before[0].ID)
	if err != nil || graph.Editions[0].Edition.ID != initialGraph.Editions[0].Edition.ID ||
		graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID != initialRendition.ID ||
		graph.Editions[0].Presentations[0].Renditions[0].Rendition.BlobID != modifiedWork.BlobID ||
		graph.Editions[0].Presentations[0].Renditions[0].Rendition.Width != 3840 {
		t.Fatalf("modified bytes did not transfer the managed rendition: %#v, %v", graph, err)
	}
	staleSeekAsset, err := database.GetGeneratedAsset(ctx, library.ID, seekAsset.ID)
	if err != nil || staleSeekAsset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("timeline change did not stale the old rendition asset: %#v, %v", staleSeekAsset, err)
	}
	shrunkMarker, err := database.GetSceneMarker(ctx, marker.ID)
	if err != nil || len(shrunkMarker.EditionTimings) != 0 {
		t.Fatalf("timeline shrink retained an unplayable edition timing: %#v, %v", shrunkMarker, err)
	}
	if artwork, err := database.GetArtwork(ctx, library.ID, storage.ArtworkTargetMarker, marker.ID, "marker"); err != nil || artwork.Status != "missing" || artwork.AssetID != "" {
		t.Fatalf("timeline shrink retained automatic marker artwork: %#v, %v", artwork, err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	sameMetadataAsset, sameMetadataJob, _, err := database.RequestSeekAsset(ctx, library.ID, modifiedWork.BlobID,
		"same-metadata-before-transfer", storage.SeekAssetParameters{Kind: storage.SeekAssetHeatmap, RenditionID: renditionID})
	if err != nil {
		t.Fatalf("request replacement timeline asset: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, sameMetadataAsset.ID, sameMetadataJob.ID); err != nil {
		t.Fatalf("claim replacement timeline asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, sameMetadataAsset.ID, sameMetadataJob.ID, "software", "software:heatmap"); err != nil {
		t.Fatalf("start replacement timeline asset: %v", err)
	}
	if _, err := database.CompleteGeneratedAsset(ctx, sameMetadataAsset.ID, sameMetadataJob.ID,
		sameMetadataAsset.ID+".json", strings.Repeat("f", 64), 10); err != nil {
		t.Fatalf("complete replacement timeline asset: %v", err)
	}
	pendingAsset, pendingJob, _, err := database.RequestSeekAsset(ctx, library.ID, modifiedWork.BlobID,
		"pending-before-transfer", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: renditionID,
			Width: 320, Height: 180, StartMS: 0, DurationMS: 1_000})
	if err != nil {
		t.Fatalf("request pending seek asset: %v", err)
	}
	runningAsset, runningJob, _, err := database.RequestSeekAsset(ctx, library.ID, modifiedWork.BlobID,
		"running-before-transfer", storage.SeekAssetParameters{Kind: storage.SeekAssetPreview, RenditionID: renditionID,
			Width: 320, Height: 180, StartMS: 1_000, DurationMS: 1_000})
	if err != nil {
		t.Fatalf("request running seek asset: %v", err)
	}
	if _, err := database.ClaimGeneratedAsset(ctx, runningAsset.ID, runningJob.ID); err != nil {
		t.Fatalf("claim running seek asset: %v", err)
	}
	if err := database.StartGeneratedAssetAttempt(ctx, runningAsset.ID, runningJob.ID, "software", "software:preview"); err != nil {
		t.Fatalf("start running seek asset: %v", err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID, "Feature.mp4", strings.Repeat("d", 64), 22)
	thirdWork, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim second modification inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: thirdWork.BlobID, Container: "mkv", VideoCodec: "hevc", Width: 3840, Height: 2160,
		DurationMS: 55_000,
	}); err != nil {
		t.Fatalf("complete second modification inspection: %v", err)
	}
	if asset, err := database.GetGeneratedAsset(ctx, library.ID, sameMetadataAsset.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("same-metadata byte replacement did not stale ready seek asset: %#v, %v", asset, err)
	}
	if asset, err := database.GetGeneratedAsset(ctx, library.ID, pendingAsset.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("byte replacement did not stale pending seek asset: %#v, %v", asset, err)
	}
	if job, err := database.GetJob(ctx, library.ID, pendingJob.ID); err != nil || job.Status != storage.JobCancelled {
		t.Fatalf("byte replacement did not cancel pending seek job: %#v, %v", job, err)
	}
	if asset, err := database.GetGeneratedAsset(ctx, library.ID, runningAsset.ID); err != nil ||
		asset.Status != string(storage.GeneratedAssetStale) {
		t.Fatalf("byte replacement did not stale running seek asset: %#v, %v", asset, err)
	}
	if job, err := database.GetJob(ctx, library.ID, runningJob.ID); err != nil || job.Status != storage.JobCancelled {
		t.Fatalf("byte replacement did not cancel running seek job: %#v, %v", job, err)
	}
	eventsForRunningJob, err := database.ListJobEvents(ctx, library.ID, runningJob.ID, 0, 20)
	if err != nil || len(eventsForRunningJob) == 0 ||
		eventsForRunningJob[len(eventsForRunningJob)-1].Status != storage.JobCancelled ||
		eventsForRunningJob[len(eventsForRunningJob)-1].Type != "cancelled" {
		t.Fatalf("input change did not append a durable terminal job event: %#v, %v", eventsForRunningJob, err)
	}
	attempts, err := database.ListGeneratedAssetAttempts(ctx, library.ID, runningAsset.ID)
	if err != nil || len(attempts) != 1 || attempts[0].Status != "cancelled" || attempts[0].Error.Code != "input_changed" {
		t.Fatalf("byte replacement did not reconcile running seek attempt: %#v, %v", attempts, err)
	}
	events, err := database.ListCatalogTransferEvents(ctx, renditionID)
	if err != nil || len(events) != 2 || events[0].FromBlobID != firstWork.BlobID ||
		events[0].ToBlobID != modifiedWork.BlobID || events[1].FromBlobID != modifiedWork.BlobID ||
		events[1].ToBlobID != thirdWork.BlobID {
		t.Fatalf("repeated modifications lost append-only transfer history: %#v, %v", events, err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("list transferred location: %#v, %v", locations, err)
	}
	locationID := locations[0].ID
	lineage, err := database.ListFileLocationLineageEvents(ctx, locationID)
	if err != nil || len(lineage) != 2 {
		t.Fatalf("repeated modifications lost location lineage: %#v, %v", lineage, err)
	}
	if err := database.DeleteLibrarySource(ctx, source.ID); err != nil {
		t.Fatalf("delete transferred source: %v", err)
	}
	if _, err := database.DeleteLibrary(ctx, library.ID, storage.DeleteLibraryOptions{Cascade: true}); err != nil {
		t.Fatalf("delete transferred library: %v", err)
	}
	retainedEvents, err := database.ListCatalogTransferEvents(ctx, renditionID)
	if err != nil || len(retainedEvents) != 2 {
		t.Fatalf("catalog deletion erased transfer audit: %#v, %v", retainedEvents, err)
	}
	retainedLineage, err := database.ListFileLocationLineageEvents(ctx, locationID)
	if err != nil || len(retainedLineage) != 2 {
		t.Fatalf("source deletion erased location lineage: %#v, %v", retainedLineage, err)
	}
}

func TestInspectionReconciliationAdoptsButNeverMovesManualGraph(t *testing.T) {
	t.Parallel()
	database := openReconciliationDatabase(t)
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Manual Catalog")
	source := createReconciliationSource(t, database, library.ID, "Primary", t.TempDir())
	observeReconciliationFile(t, database, library.ID, source.ID, "Manual.mp4", strings.Repeat("e", 64), 30)
	files, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(files) != 1 {
		t.Fatalf("list manual graph file: %#v, %v", files, err)
	}
	manual, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Curated title",
		Editions: []storage.CreateEditionParams{{Name: "Curated edition", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: files[0].BlobID, Label: "Curated"}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create manual graph before inspection: %v", err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim manual blob inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID,
		Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatalf("complete manual blob inspection: %v", err)
	}
	observeReconciliationFile(t, database, library.ID, source.ID, "Manual.mp4", strings.Repeat("f", 64), 31)
	modified, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim modified manual blob inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: modified.BlobID,
		Container: "mkv", VideoCodec: "hevc", Width: 3840, Height: 2160}); err != nil {
		t.Fatalf("complete modified manual blob inspection: %v", err)
	}
	manualAfter, err := database.GetCanonicalSceneGraph(ctx, manual.Scene.ID)
	if err != nil || manualAfter.Scene.Title != "Curated title" ||
		manualAfter.Editions[0].Presentations[0].Renditions[0].Rendition.BlobID != work.BlobID {
		t.Fatalf("scanner silently moved a manual graph: %#v, %v", manualAfter, err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 2 {
		t.Fatalf("modified manual bytes were not isolated safely: %#v, %v", scenes, err)
	}
}

func openReconciliationDatabase(t *testing.T) *storage.Database {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{
		DSN: storagetest.DSN(t),
	})
	if err != nil {
		t.Fatalf("open reconciliation database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	return database
}

func createReconciliationLibrary(t *testing.T, database *storage.Database, name string) storage.Library {
	t.Helper()
	library, err := database.CreateLibrary(context.Background(), storage.CreateLibraryParams{Name: name})
	if err != nil {
		t.Fatalf("create reconciliation library: %v", err)
	}
	return library
}

func createReconciliationSource(t *testing.T, database *storage.Database, libraryID, name, locator string) storage.LibrarySource {
	t.Helper()
	source, err := database.CreateLibrarySource(context.Background(), storage.CreateLibrarySourceParams{
		LibraryID: libraryID, Name: name, Kind: storage.LibrarySourceKindFilesystem, Locator: locator, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create reconciliation source: %v", err)
	}
	return source
}

func observeReconciliationFile(t *testing.T, database *storage.Database, libraryID, sourceID,
	relativePath, digest string, size int64) {
	t.Helper()
	ctx := context.Background()
	job, created, err := database.StartScanJob(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("start reconciliation scan: %#v, %v", job, err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("mark reconciliation scan running: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		ScanID: job.ID, LibraryID: libraryID, SourceID: sourceID, RelativePath: relativePath,
		SHA256: digest, Size: size, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatalf("commit reconciliation observation: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID},
		storage.ScanCounters{ObservedFiles: 1, HashedFiles: 1, BytesHashed: size}); err != nil {
		t.Fatalf("complete reconciliation scan: %v", err)
	}
}

func completeEmptyReconciliationScan(t *testing.T, database *storage.Database, libraryID, sourceID string) {
	t.Helper()
	ctx := context.Background()
	job, created, err := database.StartScanJob(ctx, libraryID)
	if err != nil || !created {
		t.Fatalf("start empty reconciliation scan: %#v, %v", job, err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("mark empty reconciliation scan running: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, libraryID, []string{sourceID}, storage.ScanCounters{}); err != nil {
		t.Fatalf("complete empty reconciliation scan: %v", err)
	}
}
