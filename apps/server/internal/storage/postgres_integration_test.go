package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestPostgresStorageContract(t *testing.T) {
	t.Parallel()
	runSQLStorageContract(t, "postgres", isolatedPostgresDSN(t))
}

func TestPostgresSceneIdentityMerge(t *testing.T) {
	t.Parallel()
	dsn := isolatedPostgresDSN(t)
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Identity merge " + strconv.FormatInt(time.Now().UnixNano(), 10)})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Versions", Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/versions", Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	for index, name := range []string{"scene-4k.mp4", "scene-1080p.mp4"} {
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
			LibraryID: library.ID, SourceID: source.ID, RelativePath: name,
			SHA256: strings.Repeat(string(rune('a'+index)), 64), Size: int64(1000 + index),
			ModifiedAt: now, ObservedAt: now,
		}}); err != nil {
			t.Fatal(err)
		}
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("list local versions: %#v %v", locations, err)
	}
	var sceneIDs []string
	for index, location := range locations {
		graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
			LibraryID: library.ID, Title: "The Dawnfarers",
			Editions: []storage.CreateEditionParams{{Name: location.RelativePath,
				Presentations: []storage.CreatePresentationParams{{
					Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
					FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{
						BlobID: location.BlobID, Label: []string{"4K", "1080p"}[index], DurationMS: 60_000,
					}},
				}},
			}},
		})
		if err != nil {
			t.Fatal(err)
		}
		sceneIDs = append(sceneIDs, graph.Scene.ID)
	}
	alias := []storage.CreateExternalAliasParams{{Namespace: "stashdb", ExternalID: "shared-postgres-id"}}
	for _, sceneID := range sceneIDs {
		if _, err := database.UpdateScene(ctx, sceneID, storage.UpdateSceneParams{
			Title: "The Dawnfarers", Actor: "operator", Aliases: &alias,
		}); err != nil {
			t.Fatalf("combine PostgreSQL scene versions: %v", err)
		}
	}
	page, err := database.ListScenesPage(ctx, storage.ListScenesPageParams{LibraryID: library.ID, Limit: 10})
	if err != nil || page.Total != 1 || page.Items[0].ID != sceneIDs[0] {
		t.Fatalf("PostgreSQL browse did not combine versions: %#v %v", page, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, sceneIDs[0])
	if err != nil || len(graph.Editions) != 2 {
		t.Fatalf("PostgreSQL merge lost a local rendition: %#v %v", graph, err)
	}
}

func runSQLStorageContract(t *testing.T, driver, dsn string) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open %s database: %v", driver, err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.Ready(ctx); err != nil {
		t.Fatalf("migrated %s database should be ready: %v", driver, err)
	}
	if version, err := database.SchemaVersion(ctx); err != nil || version != expectedSchemaVersion {
		t.Fatalf("expected %s schema version %d, got %d, %v", driver, expectedSchemaVersion, version, err)
	}
	reopened, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen migrated %s database: %v", driver, err)
	}
	if err := reopened.Close(); err != nil {
		t.Fatalf("close reopened %s database: %v", driver, err)
	}

	unique := driver + "-" + strconv.FormatInt(time.Now().UnixNano(), 36)
	auditDigest := sha256.Sum256([]byte("audit-" + unique))
	createdAudit, err := database.RecordAuthorizationAuditEvent(ctx,
		storage.RecordAuthorizationAuditEventParams{ActorKind: "oidc_user",
			ActorSubjectDigest: hex.EncodeToString(auditDigest[:]), ActorRole: "admin",
			Action: "POST /api/v1/libraries", Outcome: "succeeded", RequestID: "sql-contract"})
	if err != nil {
		t.Fatalf("record %s authorization audit: %v", driver, err)
	}
	auditEvents, err := database.ListAuthorizationAuditEvents(ctx, 1)
	if err != nil || len(auditEvents) != 1 || auditEvents[0].ID != createdAudit.ID ||
		auditEvents[0].ActorSubjectDigest != hex.EncodeToString(auditDigest[:]) {
		t.Fatalf("list %s authorization audit: %#v, %v", driver, auditEvents, err)
	}
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "SQL Collection " + unique})
	if err != nil {
		t.Fatalf("create %s library: %v", driver, err)
	}
	backupRecord, err := database.StartInstallationBackup(ctx, library.ID, false, false)
	if err != nil {
		t.Fatalf("start %s backup lifecycle: %v", driver, err)
	}
	if err = database.CompleteInstallationBackup(ctx, backupRecord.ID, strings.Repeat("a", 64), 123); err != nil {
		t.Fatalf("complete %s backup lifecycle: %v", driver, err)
	}
	restoredBackup, err := database.GetInstallationBackup(ctx, library.ID, backupRecord.ID)
	if err != nil || restoredBackup.Status != "completed" || restoredBackup.SizeBytes != 123 {
		t.Fatalf("read %s backup lifecycle: %#v %v", driver, restoredBackup, err)
	}
	restoreRun, err := database.CreateRestorePlan(ctx, backupRecord.ID, library.ID, strings.Repeat("b", 64), `{"dryRun":true}`)
	if err != nil {
		t.Fatalf("create %s restore plan: %v", driver, err)
	}
	if err = database.BeginRestoreApply(ctx, restoreRun.ID, library.ID, strings.Repeat("b", 64)); err != nil {
		t.Fatalf("begin %s restore apply: %v", driver, err)
	}
	if err = database.CompleteRestoreApply(ctx, restoreRun.ID); err != nil {
		t.Fatalf("complete %s restore apply: %v", driver, err)
	}
	firstLibraryPage, err := database.ListLibrariesPage(ctx, storage.ListLibrariesPageParams{Limit: 1})
	if err != nil || len(firstLibraryPage.Items) != 1 || !firstLibraryPage.HasMore {
		t.Fatalf("list first %s library page: %#v, %v", driver, firstLibraryPage, err)
	}
	secondLibraryPage, err := database.ListLibrariesPage(ctx, storage.ListLibrariesPageParams{
		AfterCreatedAt: &firstLibraryPage.Items[0].CreatedAt,
		AfterID:        firstLibraryPage.Items[0].ID,
		Limit:          1,
	})
	if err != nil || len(secondLibraryPage.Items) != 1 {
		t.Fatalf("list second %s library page: %#v, %v", driver, secondLibraryPage, err)
	}
	created, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID,
		Name:      "SQL Library " + unique, Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/sql-" + unique, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create %s library source: %v", driver, err)
	}
	if _, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID,
		Name:      "Duplicate " + unique, Kind: storage.LibrarySourceKindFilesystem,
		Locator: created.Locator, Enabled: true,
	}); !errors.Is(err, storage.ErrLibrarySourceConflict) {
		t.Fatalf("expected %s duplicate conflict, got %v", driver, err)
	}
	found, err := database.GetLibrarySource(ctx, created.ID)
	if err != nil || found.ID != created.ID {
		t.Fatalf("get %s library source: %#v, %v", driver, found, err)
	}
	installationSnapshot, err := database.ExportInstallationDatabase(ctx)
	if err != nil {
		t.Fatalf("export %s installation snapshot: %v", driver, err)
	}
	restoreDatabase, cleanupRestore := freshRestoreDatabase(t, ctx, driver)
	defer cleanupRestore()
	restorePlan, err := restoreDatabase.ApplyInstallationDatabase(ctx, installationSnapshot)
	if err != nil {
		t.Fatalf("restore %s installation snapshot: %#v %v", driver, restorePlan, err)
	}
	restoredSource, err := restoreDatabase.GetLibrarySource(ctx, created.ID)
	if err != nil || restoredSource.ID != created.ID || restoredSource.Locator != created.Locator {
		t.Fatalf("%s restore changed stable source identity: %#v %v", driver, restoredSource, err)
	}
	restoredSnapshot, err := restoreDatabase.ExportInstallationDatabase(ctx)
	if err != nil || restoredSnapshot.Checksum != installationSnapshot.Checksum {
		t.Fatalf("%s restored API state differs: %s != %s (%v)", driver, restoredSnapshot.Checksum, installationSnapshot.Checksum, err)
	}
	updated, err := database.UpdateLibrarySource(ctx, created.ID, storage.CreateLibrarySourceParams{
		LibraryID: library.ID,
		Name:      "SQL Disabled " + unique, Kind: storage.LibrarySourceKindNetwork,
		Locator: "smb://sql/" + unique, Enabled: false,
	})
	if err != nil || updated.Enabled || updated.ID != created.ID {
		t.Fatalf("update %s library source: %#v, %v", driver, updated, err)
	}
	second, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "SQL Archive " + unique, Kind: storage.LibrarySourceKindFilesystem,
		Locator: "/media/sql-archive-" + unique, Enabled: true,
	})
	if err != nil {
		t.Fatalf("create second %s library source: %v", driver, err)
	}
	listed, err := database.ListLibrarySourcesByLibrary(ctx, library.ID)
	if err != nil || len(listed) != 2 {
		t.Fatalf("list %s sources in logical library: %#v, %v", driver, listed, err)
	}
	scan, createdScan, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !createdScan {
		t.Fatalf("start %s scan job: %#v, %v", driver, scan, err)
	}
	if err := database.MarkScanJobRunning(ctx, scan.ID); err != nil {
		t.Fatalf("mark %s scan running: %v", driver, err)
	}
	digest := sha256.Sum256([]byte(unique))
	observedAt := time.Now().UTC()
	observations := []storage.ObservedFile{
		{ScanID: scan.ID, LibraryID: library.ID, SourceID: created.ID, RelativePath: "primary.mp4", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(unique)), ModifiedAt: observedAt, ObservedAt: observedAt},
		{ScanID: scan.ID, LibraryID: library.ID, SourceID: second.ID, RelativePath: "copy.mp4", SHA256: hex.EncodeToString(digest[:]), Size: int64(len(unique)), ModifiedAt: observedAt, ObservedAt: observedAt},
	}
	if err := database.CommitObservedFiles(ctx, observations); err != nil {
		t.Fatalf("commit %s observed files: %v", driver, err)
	}
	counters := storage.ScanCounters{ObservedFiles: 2, HashedFiles: 2, BytesHashed: int64(len(unique) * 2)}
	if _, err := database.CompleteScanJob(ctx, scan.ID, library.ID, []string{created.ID, second.ID}, counters); err != nil {
		t.Fatalf("finish %s scan: %v", driver, err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 2 || locations[0].BlobID != locations[1].BlobID {
		t.Fatalf("list %s exact-byte locations: %#v, %v", driver, locations, err)
	}
	inspectionWork, err := database.ClaimPendingInspection(ctx)
	if err != nil || inspectionWork.BlobID != locations[0].BlobID || len(inspectionWork.Locations) != 1 ||
		inspectionWork.Locations[0].RelativePath == "" {
		t.Fatalf("claim %s media inspection: %#v, %v", driver, inspectionWork, err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{
		BlobID: inspectionWork.BlobID, Container: "matroska,webm", DurationMS: 12345,
		VideoCodec: "hevc", Width: 3840, Height: 1920, FrameRate: "60000/1001",
		Audio:      []storage.AudioStream{{Codec: "aac", Channels: 2, ChannelLayout: "stereo", Language: "eng"}},
		Projection: "equirectangular", StereoMode: "left_right",
	}); err != nil {
		t.Fatalf("complete %s media inspection: %v", driver, err)
	}
	automaticScenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(automaticScenes) != 1 {
		t.Fatalf("%s inspection did not create exactly one scanner scene: %#v, %v", driver, automaticScenes, err)
	}
	automaticGraph, err := database.GetCanonicalSceneGraph(ctx, automaticScenes[0].ID)
	if err != nil || len(automaticGraph.Editions) != 1 || len(automaticGraph.Editions[0].Presentations) != 1 ||
		len(automaticGraph.Editions[0].Presentations[0].Renditions) != 1 ||
		len(automaticGraph.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations) != 2 {
		t.Fatalf("%s scanner graph did not converge exact locations: %#v, %v", driver, automaticGraph, err)
	}
	evidence, err := database.GetProjectionEvidence(ctx,
		automaticGraph.Editions[0].Presentations[0].Presentation.ID)
	if err != nil || evidence.ReviewStatus != "pending" || evidence.Origin != "ffprobe" {
		t.Fatalf("%s projection evidence was not reviewable: %#v, %v", driver, evidence, err)
	}
	locations, err = database.ListFileLocations(ctx, library.ID)
	if err != nil || locations[0].Inspection.Status != storage.InspectionCompleted ||
		locations[0].Inspection.AttemptCount != 1 || len(locations[0].Inspection.Audio) != 1 {
		t.Fatalf("list completed %s media inspection: %#v, %v", driver, locations, err)
	}
	if _, err := database.ClaimPendingInspection(ctx); !errors.Is(err, storage.ErrInspectionNotFound) {
		t.Fatalf("completed %s blob should not be claimed again: %v", driver, err)
	}
	locationsByPath := make(map[string]storage.FileLocation, len(locations))
	for _, location := range locations {
		locationsByPath[location.RelativePath] = location
	}
	foundLocations, err := database.FindFileLocations(ctx, library.ID, []storage.FileLocationLookup{
		{SourceID: created.ID, RelativePath: "primary.mp4"},
		{SourceID: second.ID, RelativePath: "not-present.mp4"},
	})
	if err != nil || len(foundLocations) != 1 || foundLocations[0].RelativePath != "primary.mp4" {
		t.Fatalf("find bounded %s file locations: %#v, %v", driver, foundLocations, err)
	}
	rescan, createdRescan, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !createdRescan {
		t.Fatalf("start incremental %s scan job: %#v, %v", driver, rescan, err)
	}
	if err := database.MarkScanJobRunning(ctx, rescan.ID); err != nil {
		t.Fatalf("mark incremental %s scan running: %v", driver, err)
	}
	primary := locationsByPath["primary.mp4"]
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		ScanID: rescan.ID, LocationID: primary.ID, LibraryID: library.ID, SourceID: created.ID,
		RelativePath: primary.RelativePath, BlobID: primary.BlobID, Size: primary.Size,
		ModifiedAt: primary.ModifiedAt, ObservedAt: time.Now().UTC(),
	}}); err != nil {
		t.Fatalf("commit unchanged %s observed file: %v", driver, err)
	}
	rescanCounters := storage.ScanCounters{ObservedFiles: 1, UnchangedFiles: 1}
	rescanCounters, err = database.CompleteScanJob(ctx, rescan.ID, library.ID, []string{created.ID, second.ID}, rescanCounters)
	if err != nil || rescanCounters.MissingFiles != 1 {
		t.Fatalf("reconcile incremental %s scan: %#v, %v", driver, rescanCounters, err)
	}
	retriedCounters, err := database.CompleteScanJob(ctx, rescan.ID, library.ID,
		[]string{created.ID, second.ID}, storage.ScanCounters{})
	if err != nil || retriedCounters.MissingFiles != 1 {
		t.Fatalf("retry completed %s scan idempotently: %#v, %v", driver, retriedCounters, err)
	}
	locations, err = database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 2 {
		t.Fatalf("list reconciled %s locations: %#v, %v", driver, locations, err)
	}
	for _, location := range locations {
		if location.RelativePath == "primary.mp4" && !location.Available {
			t.Fatalf("observed %s location marked missing: %#v", driver, location)
		}
		if location.RelativePath == "copy.mp4" && (location.Available || location.MissingAt == nil) {
			t.Fatalf("unobserved %s location not marked missing: %#v", driver, location)
		}
	}

	concurrentDigest := sha256.Sum256([]byte("concurrent-" + unique))
	concurrentHash := hex.EncodeToString(concurrentDigest[:])
	concurrentSize := int64(len("concurrent-" + unique))
	concurrentObservations := []storage.ObservedFile{
		{LibraryID: library.ID, SourceID: created.ID, RelativePath: "concurrent-primary.mp4", SHA256: concurrentHash, Size: concurrentSize, ModifiedAt: observedAt, ObservedAt: observedAt},
		{LibraryID: library.ID, SourceID: second.ID, RelativePath: "concurrent-copy.mp4", SHA256: concurrentHash, Size: concurrentSize, ModifiedAt: observedAt, ObservedAt: observedAt},
	}
	start := make(chan struct{})
	errorsByWorker := make(chan error, len(concurrentObservations))
	var concurrentCommits sync.WaitGroup
	for _, observation := range concurrentObservations {
		concurrentCommits.Add(1)
		go func(observation storage.ObservedFile) {
			defer concurrentCommits.Done()
			<-start
			errorsByWorker <- database.CommitObservedFiles(ctx, []storage.ObservedFile{observation})
		}(observation)
	}
	close(start)
	concurrentCommits.Wait()
	close(errorsByWorker)
	for err := range errorsByWorker {
		if err != nil {
			t.Fatalf("commit concurrent %s exact-byte location: %v", driver, err)
		}
	}
	locations, err = database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 4 {
		t.Fatalf("list concurrent %s exact-byte locations: %#v, %v", driver, locations, err)
	}
	var concurrentBlobID string
	for _, location := range locations {
		if location.RelativePath != "concurrent-primary.mp4" && location.RelativePath != "concurrent-copy.mp4" {
			continue
		}
		if concurrentBlobID == "" {
			concurrentBlobID = location.BlobID
		} else if location.BlobID != concurrentBlobID {
			t.Fatalf("concurrent %s exact-byte locations resolved to different blobs: %#v", driver, locations)
		}
	}
	vrDigest := sha256.Sum256([]byte("vr-" + unique))
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: second.ID, RelativePath: "vr.mp4",
		SHA256: hex.EncodeToString(vrDigest[:]), Size: int64(len("vr-" + unique)),
		ModifiedAt: observedAt, ObservedAt: observedAt,
	}}); err != nil {
		t.Fatalf("commit %s VR rendition: %v", driver, err)
	}
	locations, err = database.ListFileLocations(ctx, library.ID)
	if err != nil {
		t.Fatalf("list %s canonical graph blobs: %v", driver, err)
	}
	var exactBlobID, vrBlobID string
	for _, location := range locations {
		if location.RelativePath == "primary.mp4" {
			exactBlobID = location.BlobID
		}
		if location.RelativePath == "vr.mp4" {
			vrBlobID = location.BlobID
		}
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "SQL Canonical Scene " + unique,
		Aliases: []storage.CreateExternalAliasParams{{Namespace: "stash:" + driver, ExternalID: unique}},
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{
			{Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{
					{BlobID: exactBlobID, Label: "1080p", Container: "mp4", VideoCodec: "h264", Width: 1920, Height: 1080},
					{BlobID: concurrentBlobID, Label: "4K", Container: "mkv", VideoCodec: "hevc", Width: 3840, Height: 2160},
				}},
			{Kind: "vr180", Projection: "equirectangular_180", HorizontalFOV: 180, VerticalFOV: 180,
				StereoLayout: "side_by_side", EyeOrder: "left_first", LensProfile: "sql-fixture", FlatViewMode: "viewport",
				Renditions: []storage.CreateRenditionParams{{BlobID: vrBlobID, Label: "VR", Container: "mp4", VideoCodec: "hevc", Width: 7680, Height: 3840}}},
		}}},
	})
	if err != nil || len(graph.Editions) != 1 || len(graph.Editions[0].Presentations) != 2 {
		t.Fatalf("create %s canonical graph: %#v, %v", driver, graph, err)
	}
	exactAvailability := graph.Editions[0].Presentations[0].Renditions[0].Availability.AvailableLocations
	if len(exactAvailability) != 2 || countAvailableLocations(exactAvailability) != 1 {
		t.Fatalf("%s canonical graph lost replica availability: %#v", driver, exactAvailability)
	}
	verifyPlaybackResourcePublication(t, database, library, graph.Scene.ID)
	scenesBeforeConflict, err := database.ListScenes(ctx, library.ID)
	if err != nil {
		t.Fatalf("list %s scenes before transaction rollback: %v", driver, err)
	}
	_, err = database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Alias conflict " + unique,
		Aliases: []storage.CreateExternalAliasParams{{Namespace: "stash:" + driver, ExternalID: unique}},
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "viewport",
			Renditions: []storage.CreateRenditionParams{{BlobID: exactBlobID, Label: "1080p"}},
		}}}},
	})
	if err == nil {
		t.Fatalf("expected %s alias constraint conflict", driver)
	}
	scenesAfterConflict, listErr := database.ListScenes(ctx, library.ID)
	if listErr != nil || len(scenesAfterConflict) != len(scenesBeforeConflict) {
		t.Fatalf("%s alias conflict left a partial graph: before=%d after=%d err=%v",
			driver, len(scenesBeforeConflict), len(scenesAfterConflict), listErr)
	}
	invalidGraph := storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Invalid " + unique,
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", HorizontalFOV: -1, StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "viewport", Renditions: []storage.CreateRenditionParams{{BlobID: exactBlobID, Label: "1080p"}},
		}}}},
	}
	if _, err := database.CreateCanonicalSceneGraph(ctx, invalidGraph); !errors.Is(err, storage.ErrInvalidCanonicalGraph) {
		t.Fatalf("%s accepted graph outside the public numeric contract: %v", driver, err)
	}
	parentTag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "SQL parent " + unique,
	})
	if err != nil {
		t.Fatalf("create %s relational parent: %v", driver, err)
	}
	childTag, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "SQL child " + unique,
		ParentID: parentTag.ID,
	})
	if err != nil {
		t.Fatalf("create %s relational child: %v", driver, err)
	}
	if err := database.SetSceneCatalogEntities(ctx, graph.Scene.ID, storage.CatalogEntityTag,
		[]string{childTag.ID}); err != nil {
		t.Fatalf("relate %s scene tag: %v", driver, err)
	}
	markerEnd := int64(2_000)
	marker, err := database.CreateSceneMarker(ctx, storage.CreateSceneMarkerParams{
		SceneID: graph.Scene.ID, Title: "SQL marker " + unique, StartMS: 1_000, EndMS: &markerEnd,
		TagIDs: []string{childTag.ID},
	})
	if err != nil || len(marker.Tags) != 1 {
		t.Fatalf("create %s tagged marker: %#v, %v", driver, marker, err)
	}
	mergedTag, err := database.MergeCatalogEntities(ctx, parentTag.ID, childTag.ID, "sql_contract")
	if err != nil || mergedTag.SceneCount != 1 || len(mergedTag.Children) != 0 {
		t.Fatalf("merge %s relational identity: %#v, %v", driver, mergedTag, err)
	}
	provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
		LibraryID: library.ID, Key: "sql-provider-" + unique, Name: "SQL provider " + unique,
		Version: "1", Endpoint: "https://metadata.invalid/claims", SecretReference: "VELVET_METADATA_SQL",
		AllowedFields: []string{"name"}, Timeout: 5 * time.Second, MaxResultBytes: 64 << 10,
	})
	if err != nil || provider.OutboundEnabled || provider.IncludeDrafts || provider.IncludeFingerprints {
		t.Fatalf("create private-by-default %s metadata provider: %#v, %v", driver, provider, err)
	}
	manualClaim := func(key string) []storage.CreateMetadataClaimParams {
		return []storage.CreateMetadataClaimParams{{Field: "name", ValueJSON: json.RawMessage(`"Manual"`),
			Provider: key, ProviderVersion: "1", EvidenceJSON: json.RawMessage(`{}`), Confidence: 1, Authority: 1}}
	}
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityTag, Name: "SQL configured claim " + unique, Claims: manualClaim(provider.Key),
	}); !errors.Is(err, storage.ErrCatalogEntityInvalid) {
		t.Fatalf("%s accepted a manual claim naming a configured provider: %v", driver, err)
	}
	if _, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: storage.CatalogEntityTag, Name: "SQL manual claim " + unique, Claims: manualClaim("sql-notes"),
	}); err != nil {
		t.Fatalf("%s refused a manual claim naming no configured provider: %v", driver, err)
	}
	provider, err = database.UpdateMetadataProviderPolicy(ctx, provider.ID,
		storage.UpdateMetadataProviderPolicyParams{OutboundEnabled: true}, "sql-admin")
	if err != nil || !provider.OutboundEnabled {
		t.Fatalf("enable audited %s provider policy: %#v, %v", driver, provider, err)
	}
	claims, err := database.AccumulateMetadataClaims(ctx, provider.ID, mergedTag.Entity.ID,
		[]storage.ProviderMetadataClaim{{Field: "name", ValueJSON: json.RawMessage(`"Provider tag"`),
			EvidenceJSON: json.RawMessage(`{"source":"sql"}`), Confidence: 0.9, Authority: 10,
			ObservedAt: observedAt}})
	if err != nil || len(claims) != 1 {
		t.Fatalf("accumulate %s metadata provenance: %#v, %v", driver, claims, err)
	}
	resolution, err := database.ResolveMetadataField(ctx, mergedTag.Entity.ID, "name")
	if err != nil || resolution.Source != storage.MetadataResolutionClaim || resolution.ProviderKey != provider.Key {
		t.Fatalf("resolve %s metadata provenance: %#v, %v", driver, resolution, err)
	}
	if _, resolution, err = database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{
		EntityID: mergedTag.Entity.ID, Field: "name", ValueJSON: json.RawMessage(`"Operator tag"`), Actor: "sql-admin",
	}); err != nil || resolution.Source != storage.MetadataResolutionOverride {
		t.Fatalf("set reversible %s metadata override: %#v, %v", driver, resolution, err)
	}
	cleared, err := database.ClearMetadataOverride(ctx, mergedTag.Entity.ID, "name", "sql-admin")
	if err != nil || cleared == nil || cleared.Source != storage.MetadataResolutionClaim {
		t.Fatalf("clear reversible %s metadata override: %#v, %v", driver, cleared, err)
	}
	mergeSource, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
		LibraryID: library.ID, Kind: storage.CatalogEntityTag, Name: "SQL metadata merge source " + unique,
	})
	if err != nil {
		t.Fatalf("create %s metadata merge source: %v", driver, err)
	}
	if _, err := database.AccumulateMetadataClaims(ctx, provider.ID, mergeSource.ID,
		[]storage.ProviderMetadataClaim{{Field: "name", ValueJSON: json.RawMessage(`"Source provider tag"`),
			EvidenceJSON: json.RawMessage(`{"source":"sql-merge"}`), Confidence: 0.8, Authority: 5,
			ObservedAt: observedAt}}); err != nil {
		t.Fatalf("accumulate %s source merge metadata: %v", driver, err)
	}
	for entityID, value := range map[string]string{mergedTag.Entity.ID: `"Destination choice"`, mergeSource.ID: `"Source choice"`} {
		if _, _, err := database.SetMetadataOverride(ctx, storage.SetMetadataOverrideParams{EntityID: entityID,
			Field: "name", ValueJSON: json.RawMessage(value), Actor: "sql-admin"}); err != nil {
			t.Fatalf("set conflicting %s merge override: %v", driver, err)
		}
	}
	if _, err := database.MergeCatalogEntities(ctx, mergedTag.Entity.ID, mergeSource.ID, "sql_metadata_merge"); err != nil {
		t.Fatalf("merge conflicting %s metadata identities: %v", driver, err)
	}
	overrideHistory, err := database.ListMetadataOverrideHistory(ctx, mergedTag.Entity.ID, "name")
	foundMergedOverride := false
	for _, override := range overrideHistory {
		if override.ClearedAt != nil && override.ClearedBy == "merge:sql_metadata_merge" {
			foundMergedOverride = true
		}
	}
	if err != nil || !foundMergedOverride {
		t.Fatalf("%s metadata merge lost conflict provenance: %#v, %v", driver, overrideHistory, err)
	}
	secondGraph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "SQL duplicate scene " + unique,
		Editions: []storage.CreateEditionParams{{Name: "Original", Presentations: []storage.CreatePresentationParams{{
			Kind: "flat", Projection: "rectilinear", StereoLayout: "mono", EyeOrder: "not_applicable",
			FlatViewMode: "native", Renditions: []storage.CreateRenditionParams{{BlobID: exactBlobID, Label: "Replica"}},
		}}}},
	})
	if err != nil {
		t.Fatalf("create %s duplicate scene graph: %v", driver, err)
	}
	candidate, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
		LibraryID: library.ID, LeftSceneID: graph.Scene.ID, RightSceneID: secondGraph.Scene.ID,
		SuggestedRelationship: storage.DedupeRelationshipExactBytes, Score: 1,
		Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidenceExactBytes,
			Algorithm: "sha256", AlgorithmVersion: "1", Score: 1,
			ObservationsJSON: json.RawMessage(`{"match":true}`), ObservedAt: observedAt}},
	})
	if err != nil || candidate.EvidenceRevision != 1 || len(candidate.Evidence) != 1 {
		t.Fatalf("persist %s dedupe evidence: %#v, %v", driver, candidate, err)
	}
	candidate, decision, err := database.ReviewDedupeCandidate(ctx, candidate.ID,
		storage.ReviewDedupeCandidateParams{Decision: storage.DedupeDecisionKeepSeparate,
			Classification: storage.DedupeRelationshipEdition, EvidenceRevision: candidate.EvidenceRevision,
			ExpectedReviewedRevision: candidate.ReviewedRevision, Actor: "sql-admin", Reason: "SQL contract"})
	if err != nil || candidate.ReviewStatus != storage.DedupeReviewKeepSeparate || decision.EvidenceRevision != 1 {
		t.Fatalf("persist %s dedupe decision: %#v, %#v, %v", driver, candidate, decision, err)
	}
	unchanged, err := database.UpsertDedupeCandidate(ctx, storage.UpsertDedupeCandidateParams{
		LibraryID: library.ID, LeftSceneID: secondGraph.Scene.ID, RightSceneID: graph.Scene.ID,
		SuggestedRelationship: storage.DedupeRelationshipExactBytes, Score: 1,
		Evidence: []storage.DedupeEvidenceInput{{Kind: storage.DedupeEvidenceExactBytes,
			Algorithm: "sha256", AlgorithmVersion: "1", Score: 1,
			ObservationsJSON: json.RawMessage(`{"match":true}`), ObservedAt: observedAt.Add(time.Minute)}},
	})
	if err != nil || unchanged.ReviewStatus != storage.DedupeReviewKeepSeparate || unchanged.EvidenceRevision != 1 {
		t.Fatalf("unchanged %s dedupe evidence reopened decision: %#v, %v", driver, unchanged, err)
	}
	sharedJob, createdJob, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "sql-job-" + unique, MaxAttempts: 2,
		ProgressTotal: 1, ProgressUnit: "steps"})
	if err != nil || !createdJob {
		t.Fatalf("create %s durable job: %#v, %v, %v", driver, sharedJob, createdJob, err)
	}
	replayedJob, createdJob, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "sql-job-" + unique, MaxAttempts: 2,
		ProgressTotal: 1, ProgressUnit: "steps"})
	if err != nil || createdJob || replayedJob.ID != sharedJob.ID {
		t.Fatalf("replay %s idempotent job: %#v, %v, %v", driver, replayedJob, createdJob, err)
	}
	claimedJob, err := database.ClaimJob(ctx, sharedJob.ID, "sql-worker", time.Minute)
	if err != nil || claimedJob.Status != storage.JobRunning {
		t.Fatalf("claim %s durable job: %#v, %v", driver, claimedJob, err)
	}
	terminalJob, err := database.FinishJob(ctx, sharedJob.ID, storage.FinishJobParams{
		WorkerID: "sql-worker", Status: storage.JobSucceeded, Result: json.RawMessage(`{"sql":true}`)})
	if err != nil || terminalJob.Status != storage.JobSucceeded {
		t.Fatalf("finish %s durable job: %#v, %v", driver, terminalJob, err)
	}
	jobEvents, err := database.ListJobEvents(ctx, library.ID, sharedJob.ID, 1, 20)
	if err != nil || len(jobEvents) != 2 || jobEvents[len(jobEvents)-1].Status != storage.JobSucceeded {
		t.Fatalf("reconnect %s durable job events: %#v, %v", driver, jobEvents, err)
	}
	resolved, err := database.ResolveExternalAlias(ctx, "stash:"+driver, unique)
	if err != nil || resolved != graph.Scene.ID {
		t.Fatalf("resolve %s canonical alias: %q, %v", driver, resolved, err)
	}
	updatedGraph, err := database.UpdateScene(ctx, graph.Scene.ID, storage.UpdateSceneParams{Title: "Updated SQL Scene " + unique})
	if err != nil || updatedGraph.Scene.ID != graph.Scene.ID || len(updatedGraph.Aliases) != 1 {
		t.Fatalf("update %s canonical identity: %#v, %v", driver, updatedGraph, err)
	}
	// Preserve the complete applied prefix: missing historical migrations are
	// corruption, not a valid replay fixture, and must fail startup.
	replayed, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("replay %s canonical migration: %v", driver, err)
	}
	replayedGraph, replayErr := replayed.GetCanonicalSceneGraph(ctx, graph.Scene.ID)
	closeErr := replayed.Close()
	if replayErr != nil || closeErr != nil || replayedGraph.Scene.ID != graph.Scene.ID || len(replayedGraph.Aliases) != 1 {
		t.Fatalf("%s migration replay changed canonical identity: %#v, read=%v close=%v",
			driver, replayedGraph, replayErr, closeErr)
	}
	if err := database.DeleteLibrarySource(ctx, created.ID); err != nil {
		t.Fatalf("delete %s library source: %v", driver, err)
	}
	if err := database.DeleteLibrarySource(ctx, second.ID); err != nil {
		t.Fatalf("delete second %s library source: %v", driver, err)
	}
	if _, err := database.DeleteLibrary(ctx, library.ID, storage.DeleteLibraryOptions{Cascade: true}); err != nil {
		t.Fatalf("delete %s library: %v", driver, err)
	}
	events, err := database.ListMetadataProviderEvents(ctx, provider.ID, 20)
	if err != nil || len(events) < 3 {
		t.Fatalf("deleted %s library lost durable provider audit: %#v, %v", driver, events, err)
	}
	if _, err := database.ResolveExternalAlias(ctx, "stash:"+driver, unique); !errors.Is(err, storage.ErrExternalAliasNotFound) {
		t.Fatalf("deleted %s library left an external alias behind: %v", driver, err)
	}
	if _, err := database.GetLibrarySource(ctx, created.ID); !errors.Is(err, storage.ErrLibrarySourceNotFound) {
		t.Fatalf("deleted %s source should be missing, got %v", driver, err)
	}
}

func freshRestoreDatabase(t *testing.T, ctx context.Context, driver string) (*storage.Database, func()) {
	t.Helper()
	target, err := storage.Open(ctx, storage.Config{DSN: storagetest.EmptyDSN(t)})
	if err != nil {
		t.Fatalf("open fresh %s restore database: %v", driver, err)
	}
	return target, func() { _ = target.Close() }
}

// isolatedPostgresDSN gives a test its own empty database so reruns against the
// same server never see rows left behind by earlier runs.
func isolatedPostgresDSN(t *testing.T) string {
	t.Helper()
	return storagetest.EmptyDSN(t)
}

func countAvailableLocations(locations []storage.AvailableLocation) int {
	count := 0
	for _, location := range locations {
		if location.Available {
			count++
		}
	}
	return count
}
