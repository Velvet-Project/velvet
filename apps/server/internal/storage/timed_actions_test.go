package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestScanReconciliationBindsMultiAxisSidecarsToConcreteRendition(t *testing.T) {
	for _, test := range []struct {
		name             string
		authorityAtWrite bool
	}{
		{name: "manual before reconciliation"},
		{name: "manual after authority read", authorityAtWrite: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			testTimedActionReconciliation(t, test.authorityAtWrite)
		})
	}
}

func testTimedActionReconciliation(t *testing.T, authorityAtWrite bool) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Interactive"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatalf("create source: %v", err)
	}
	job, created, err := database.StartScanJob(ctx, library.ID)
	if err != nil || !created {
		t.Fatalf("start scan: %#v %v", job, err)
	}
	if err := database.MarkScanJobRunning(ctx, job.ID); err != nil {
		t.Fatalf("start scan work: %v", err)
	}
	now := time.Now().UTC()
	observed := []storage.ObservedFile{
		{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "set/scene.funscript",
			SHA256: strings.Repeat("a", 64), Size: 48, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0",
				ParseStatus: "playable", ParserVersion: "funscript-v1", ActionCount: 2,
				FirstAtMS: 100, LastAtMS: 1500, PositionMin: 0, PositionMax: 100,
				NormalizedActionsJSON: `[{"at":100,"pos":0},{"at":1500,"pos":100}]`,
				SummaryVersion:        "funscript-summary-v1", HeatmapJSON: `[0,100]`, AverageSpeed: 71.43,
				PeakSpeed: 71.43, ActiveDurationMS: 1400}},
		{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "set/scene.twist.funscript",
			SHA256: strings.Repeat("b", 64), Size: 50, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "twist", DetectedVersion: "1.0",
				ParseStatus: "playable", ParserVersion: "funscript-v1", ActionCount: 2,
				FirstAtMS: 100, LastAtMS: 500, PositionMin: 20, PositionMax: 80,
				NormalizedActionsJSON: `[{"at":100,"pos":20},{"at":500,"pos":80}]`}},
		{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "set/scene.mp4",
			SHA256: strings.Repeat("c", 64), Size: 1024, ModifiedAt: now, ObservedAt: now},
	}
	if err := database.CommitObservedFiles(ctx, observed); err != nil {
		t.Fatalf("commit scan observations: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID},
		storage.ScanCounters{ObservedFiles: 3, HashedFiles: 3}); err != nil {
		t.Fatalf("complete scan: %v", err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim media inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 1000, VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatalf("complete media inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("list scene: %#v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatalf("get scene: %v", err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	tracks, err := database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil {
		t.Fatalf("list timed actions: %v", err)
	}
	if len(tracks) != 2 || tracks[0].Axis != "stroke" || tracks[1].Axis != "twist" ||
		tracks[0].RenditionID != renditionID || tracks[1].RenditionID != renditionID {
		t.Fatalf("sidecars were not bound to the selected rendition: %#v", tracks)
	}
	if tracks[0].DiagnosticCode != "timeline_out_of_range" || tracks[1].DiagnosticCode != "" {
		t.Fatalf("rendition timeline diagnostics were not retained: %#v", tracks)
	}
	if tracks[0].SummaryVersion != "funscript-summary-v1" || len(tracks[0].Heatmap) != 2 ||
		tracks[0].Heatmap[1] != 100 || tracks[0].ActiveDurationMS != 1400 {
		t.Fatalf("precomputed timed-action summary did not round-trip: %#v", tracks[0])
	}
	replacement := storage.ObservedFile{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "set/scene.funscript", SHA256: strings.Repeat("d", 64), Size: 49,
		ModifiedAt: now.Add(time.Second), ObservedAt: now.Add(time.Second),
		TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0",
			ParseStatus: "playable", ParserVersion: "funscript-v1", ActionCount: 2,
			FirstAtMS: 150, LastAtMS: 550, PositionMin: 5, PositionMax: 95,
			NormalizedActionsJSON: `[{"at":150,"pos":5},{"at":550,"pos":95}]`}}
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{replacement}); err != nil {
		t.Fatalf("refresh ordinary automatic binding: %v", err)
	}
	initialAssetID := tracks[0].AssetID
	tracks, err = database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil || len(tracks) != 2 || tracks[0].AssetID == initialAssetID ||
		tracks[0].ChecksumSHA256 != replacement.SHA256 || tracks[0].AssociationMethod != "sidecar" ||
		!tracks[0].Enabled || tracks[0].BindingOffsetMS != 0 {
		t.Fatalf("automatic binding did not refresh: %#v %v", tracks, err)
	}
	automaticAssetID, manualAssetID := tracks[0].AssetID, tracks[1].AssetID
	replacement.SHA256 = strings.Repeat("e", 64)
	replacement.ModifiedAt = now.Add(2 * time.Second)
	replacement.ObservedAt = replacement.ModifiedAt
	if authorityAtWrite {
		// Authority changes after the scanner read it and before its write:
		// another transaction holds the stroke binding while the scan runs,
		// and makes it manual once the scan's upsert waits for that row. The
		// upsert must then leave the manual binding as it is.
		raw, err := sql.Open("pgx", dsn)
		if err != nil {
			t.Fatalf("open authority fixture: %v", err)
		}
		t.Cleanup(func() { _ = raw.Close() })
		holder, err := raw.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = holder.Rollback() }()
		if _, err := holder.ExecContext(ctx, `SELECT 1 FROM media_timed_action_bindings
			WHERE rendition_id = $1 AND axis = 'stroke' FOR UPDATE`, renditionID); err != nil {
			t.Fatalf("hold the stroke binding: %v", err)
		}
		scanned := make(chan error, 1)
		go func() { scanned <- database.CommitObservedFiles(ctx, []storage.ObservedFile{replacement}) }()
		for deadline := time.Now().Add(10 * time.Second); ; {
			var waiting int
			if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
				WHERE datname = current_database() AND wait_event_type = 'Lock'
				AND query LIKE '%INSERT INTO media_timed_action_bindings%'`).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting > 0 {
				break
			}
			select {
			case err := <-scanned:
				t.Fatalf("the scan wrote without waiting for the held binding: %v", err)
			default:
			}
			if time.Now().After(deadline) {
				t.Fatal("the scan never waited for the held binding")
			}
			time.Sleep(10 * time.Millisecond)
		}
		if _, err := holder.ExecContext(ctx, `UPDATE media_timed_action_bindings
			SET asset_id = (SELECT asset_id FROM media_timed_action_bindings
				WHERE rendition_id = $1 AND axis = 'twist'),
				association_method = 'manual', enabled = FALSE, binding_offset_ms = 42
			WHERE rendition_id = $1 AND axis = 'stroke'`, renditionID); err != nil {
			t.Fatalf("make the stroke binding manual: %v", err)
		}
		if err := holder.Commit(); err != nil {
			t.Fatal(err)
		}
		if err := <-scanned; err != nil {
			t.Fatalf("refresh automatic sidecar: %v", err)
		}
	} else {
		manual, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
			AssetID: manualAssetID, Axis: "stroke", BindingOffsetMS: 42, Enabled: false})
		if err != nil || manual.AssociationMethod != "manual" || manual.Enabled {
			t.Fatalf("set manual authority: %#v %v", manual, err)
		}
		if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{replacement}); err != nil {
			t.Fatalf("refresh automatic sidecar: %v", err)
		}
	}
	tracks, err = database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil || len(tracks) != 2 || tracks[0].AssetID != manualAssetID || tracks[0].AssociationMethod != "manual" ||
		tracks[0].BindingOffsetMS != 42 || tracks[0].Enabled {
		t.Fatalf("automatic reconciliation replaced manual authority: %#v %v", tracks, err)
	}
	locations, err := database.FindTimedActionLocations(ctx, library.ID, []storage.FileLocationLookup{
		{SourceID: source.ID, RelativePath: replacement.RelativePath},
	})
	if err != nil || len(locations) != 1 || !locations[0].Available ||
		locations[0].AssetID == automaticAssetID || locations[0].AssetID == manualAssetID ||
		!locations[0].ObservedAt.Equal(replacement.ObservedAt) {
		t.Fatalf("skipped binding update did not commit the sidecar observation: %#v %v", locations, err)
	}
	manual, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: locations[0].AssetID, Axis: "stroke", BindingOffsetMS: -12, Enabled: true})
	if err != nil || manual.AssetID != locations[0].AssetID || manual.AssociationMethod != "manual" ||
		!manual.Enabled || manual.BindingOffsetMS != -12 {
		t.Fatalf("edit existing manual authority: %#v %v", manual, err)
	}
	corrected, err := database.SetTimedActionBinding(ctx, library.ID, renditionID,
		storage.SetTimedActionBindingParams{AssetID: tracks[1].AssetID, PreviousAxis: "twist", Axis: "roll",
			BindingOffsetMS: tracks[1].BindingOffsetMS, Enabled: true})
	if err != nil || corrected.Axis != "roll" {
		t.Fatalf("correct timed-action axis atomically: %#v %v", corrected, err)
	}
	tracks, err = database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil || len(tracks) != 2 || tracks[0].Axis != "roll" || tracks[1].Axis != "stroke" {
		t.Fatalf("axis correction retained an obsolete binding: %#v %v", tracks, err)
	}
}

func TestTimedActionVariantsKeepOneDefaultPerAxis(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Variants"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	script := func(path, digit string) storage.ObservedFile {
		return storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: path,
			SHA256: strings.Repeat(digit, 64), Size: 48, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0", ParseStatus: "playable",
				ParserVersion: "funscript-v1", ActionCount: 2, FirstAtMS: 100, LastAtMS: 500,
				NormalizedActionsJSON: `[{"at":100,"pos":0},{"at":500,"pos":100}]`}}
	}
	files := []storage.ObservedFile{script("scene.funscript", "a"), script("soft.funscript", "b"),
		script("intense.funscript", "d"), {LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4",
			SHA256: strings.Repeat("c", 64), Size: 1024, ModifiedAt: now, ObservedAt: now}}
	for _, digit := range []string{"e", "f"} {
		files = append(files, script("extra"+digit+".funscript", digit))
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 1000, VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("seed scene: %+v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	assets := map[string]string{}
	lookups := []storage.FileLocationLookup{}
	for _, file := range files {
		if file.TimedAction != nil {
			lookups = append(lookups, storage.FileLocationLookup{SourceID: source.ID, RelativePath: file.RelativePath})
		}
	}
	locations, err := database.FindTimedActionLocations(ctx, library.ID, lookups)
	if err != nil {
		t.Fatal(err)
	}
	for _, location := range locations {
		assets[location.RelativePath] = location.AssetID
	}
	defaults := func() map[string]bool {
		tracks, err := database.ListRenditionTimedActions(ctx, library.ID, renditionID)
		if err != nil {
			t.Fatal(err)
		}
		result := map[string]bool{}
		count := 0
		for _, track := range tracks {
			result[track.Variant] = track.IsDefault
			if track.IsDefault {
				count++
			}
		}
		if len(tracks) > 0 && count != 1 {
			t.Fatalf("axis has %d defaults: %+v", count, tracks)
		}
		return result
	}
	if got := defaults(); len(got) != 1 || !got[""] {
		t.Fatalf("the sidecar is not the sole default: %v", got)
	}
	yes := true
	soft, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: assets["soft.funscript"], Axis: "stroke", Variant: "soft", Label: " Soft ", Default: &yes, Enabled: true})
	if err != nil || soft.Label != "Soft" || !soft.IsDefault {
		t.Fatalf("bind the soft variant: %+v %v", soft, err)
	}
	if got := defaults(); len(got) != 2 || got[""] || !got["soft"] {
		t.Fatalf("the new default did not replace the old one: %v", got)
	}
	if _, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: assets["intense.funscript"], Axis: "stroke", Variant: "intense", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	if got := defaults(); !got["soft"] || got["intense"] {
		t.Fatalf("a variant bound without a default choice took the default: %v", got)
	}
	if _, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: assets["extrae.funscript"], Axis: "stroke", Variant: "extra", Enabled: true}); err != nil {
		t.Fatal(err)
	}
	_, err = database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: assets["extraf.funscript"], Axis: "stroke", Variant: "fifth", Enabled: true})
	if !errors.Is(err, storage.ErrTimedActionInvalid) {
		t.Fatalf("a fifth variant was accepted: %v", err)
	}
	if _, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
		AssetID: assets["extraf.funscript"], Axis: "stroke", Variant: "Bad Name", Enabled: true}); !errors.Is(err, storage.ErrTimedActionInvalid) {
		t.Fatalf("an invalid variant name was accepted: %v", err)
	}
	variant := "soft"
	if err := database.DeleteTimedActionBinding(ctx, library.ID, renditionID, "stroke", &variant); err != nil {
		t.Fatal(err)
	}
	if got := defaults(); len(got) != 3 || !got[""] {
		t.Fatalf("deleting the default did not promote another: %v", got)
	}
	if err := database.DeleteTimedActionBinding(ctx, library.ID, renditionID, "stroke", nil); err != nil {
		t.Fatal(err)
	}
	if got := defaults(); len(got) != 0 {
		t.Fatalf("deleting the axis left variants: %v", got)
	}
}

func TestTimedActionRescanKeepsThePerAxisVariantLimit(t *testing.T) {
	t.Parallel()
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Variant limit"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	script := func(path, digit string) storage.ObservedFile {
		return storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: path,
			SHA256: strings.Repeat(digit, 64), Size: 48, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0", ParseStatus: "playable",
				ParserVersion: "funscript-v1", ActionCount: 2, FirstAtMS: 100, LastAtMS: 500,
				NormalizedActionsJSON: `[{"at":100,"pos":0},{"at":500,"pos":100}]`}}
	}
	variants := []string{"one", "two", "three", "four"}
	files := []storage.ObservedFile{script("scene.funscript", "a"), {LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: strings.Repeat("c", 64), Size: 1024, ModifiedAt: now, ObservedAt: now}}
	for index, name := range variants {
		files = append(files, script(name+".funscript", string(rune('d'+index))))
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 1000, VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("seed scene: %+v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	lookups := []storage.FileLocationLookup{}
	for _, name := range variants {
		lookups = append(lookups, storage.FileLocationLookup{SourceID: source.ID, RelativePath: name + ".funscript"})
	}
	locations, err := database.FindTimedActionLocations(ctx, library.ID, lookups)
	if err != nil || len(locations) != len(variants) {
		t.Fatalf("find variant scripts: %+v %v", locations, err)
	}
	unnamed := ""
	if err := database.DeleteTimedActionBinding(ctx, library.ID, renditionID, "stroke", &unnamed); err != nil {
		t.Fatal(err)
	}
	for _, location := range locations {
		name := strings.TrimSuffix(location.RelativePath, ".funscript")
		if _, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
			AssetID: location.AssetID, Axis: "stroke", Variant: name, Enabled: true}); err != nil {
			t.Fatalf("bind variant %s: %v", name, err)
		}
	}
	rescanned := script("scene.funscript", "b")
	rescanned.ModifiedAt, rescanned.ObservedAt = now.Add(time.Second), now.Add(time.Second)
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{rescanned}); err != nil {
		t.Fatal(err)
	}
	tracks, err := database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != storage.MaxTimedActionVariants {
		t.Fatalf("a rescan put %d variants on one axis: %+v", len(tracks), tracks)
	}
	for _, track := range tracks {
		if track.Variant == "" {
			t.Fatalf("a rescan added a fifth, unnamed variant: %+v", tracks)
		}
	}
}

func TestTimedActionRescanWaitsForAConcurrentBind(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Variant race"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{LibraryID: library.ID,
		Name: "Media", Kind: storage.LibrarySourceKindFilesystem, Locator: t.TempDir(), Enabled: true})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	script := func(path, digit string) storage.ObservedFile {
		return storage.ObservedFile{LibraryID: library.ID, SourceID: source.ID, RelativePath: path,
			SHA256: strings.Repeat(digit, 64), Size: 48, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0", ParseStatus: "playable",
				ParserVersion: "funscript-v1", ActionCount: 2, FirstAtMS: 100, LastAtMS: 500,
				NormalizedActionsJSON: `[{"at":100,"pos":0},{"at":500,"pos":100}]`}}
	}
	variants := []string{"one", "two", "three", "four"}
	files := []storage.ObservedFile{script("scene.funscript", "a"), {LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "scene.mp4", SHA256: strings.Repeat("c", 64), Size: 1024, ModifiedAt: now, ObservedAt: now}}
	for index, name := range variants {
		files = append(files, script(name+".funscript", string(rune('d'+index))))
	}
	if err := database.CommitObservedFiles(ctx, files); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 1000, VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("seed scene: %+v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	renditionID := graph.Editions[0].Presentations[0].Renditions[0].Rendition.ID
	lookups := []storage.FileLocationLookup{}
	for _, name := range variants {
		lookups = append(lookups, storage.FileLocationLookup{SourceID: source.ID, RelativePath: name + ".funscript"})
	}
	locations, err := database.FindTimedActionLocations(ctx, library.ID, lookups)
	if err != nil || len(locations) != len(variants) {
		t.Fatalf("find variant scripts: %+v %v", locations, err)
	}
	unnamed := ""
	if err := database.DeleteTimedActionBinding(ctx, library.ID, renditionID, "stroke", &unnamed); err != nil {
		t.Fatal(err)
	}
	var fourth string
	for _, location := range locations {
		name := strings.TrimSuffix(location.RelativePath, ".funscript")
		if name == "four" {
			fourth = location.AssetID
			continue
		}
		if _, err := database.SetTimedActionBinding(ctx, library.ID, renditionID, storage.SetTimedActionBindingParams{
			AssetID: location.AssetID, Axis: "stroke", Variant: name, Enabled: true}); err != nil {
			t.Fatalf("bind variant %s: %v", name, err)
		}
	}

	// Simulate a manual bind claiming the final slot under the rendition lock.
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	bind, err := raw.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = bind.Rollback() }()
	if _, err := bind.ExecContext(ctx, `SELECT id FROM renditions WHERE id=$1 FOR UPDATE`, renditionID); err != nil {
		t.Fatal(err)
	}
	stamp := now.Format(time.RFC3339Nano)
	if _, err := bind.ExecContext(ctx, `INSERT INTO media_timed_action_bindings
		(rendition_id,asset_id,axis,binding_offset_ms,association_method,confidence,enabled,created_at,updated_at,
		variant,label,is_default) VALUES ($1,$2,'stroke',0,'manual',1,true,$3,$3,'four','',false)`,
		renditionID, fourth, stamp); err != nil {
		t.Fatal(err)
	}

	rescanned := script("scene.funscript", "b")
	rescanned.ModifiedAt, rescanned.ObservedAt = now.Add(time.Second), now.Add(time.Second)
	done := make(chan error, 1)
	go func() { done <- database.CommitObservedFiles(ctx, []storage.ObservedFile{rescanned}) }()
	for waiting := 0; waiting == 0; {
		select {
		case err := <-done:
			t.Fatalf("the rescan finished while a bind held the rendition: %v", err)
		case <-time.After(20 * time.Millisecond):
		}
		if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM pg_stat_activity
			WHERE datname=current_database() AND wait_event_type='Lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := bind.Commit(); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	tracks, err := database.ListRenditionTimedActions(ctx, library.ID, renditionID)
	if err != nil {
		t.Fatal(err)
	}
	if len(tracks) != storage.MaxTimedActionVariants {
		t.Fatalf("a rescan racing a bind put %d variants on one axis: %+v", len(tracks), tracks)
	}
}
