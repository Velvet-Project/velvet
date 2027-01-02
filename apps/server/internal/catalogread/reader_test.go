package catalogread_test

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	_ "github.com/jackc/pgx/v5/stdlib"

	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type catalogFixture struct {
	database    *storage.Database
	library     storage.Library
	other       storage.Library
	sceneID     string
	renditionID string
	blobID      string
}

func TestReaderAssemblesViews(t *testing.T) {
	runReaderContract(t, storagetest.Open(t))
}

func runReaderContract(t *testing.T, database *storage.Database) {
	fixture := newCatalogFixture(t, database)
	reader := catalogread.New(database)
	t.Run("scene view", func(t *testing.T) { assertSceneView(t, fixture, reader) })
	t.Run("missing scene", func(t *testing.T) {
		if _, err := reader.Scene(context.Background(), "00000000-0000-4000-8000-000000000000"); !errors.Is(err, storage.ErrSceneNotFound) {
			t.Fatalf("missing scene error = %v", err)
		}
	})
	t.Run("entity view", func(t *testing.T) { assertEntityView(t, fixture, reader) })
	t.Run("scene summaries", func(t *testing.T) {
		ctx := context.Background()
		summaries, err := reader.SceneSummaries(ctx, []string{fixture.sceneID, "absent"}, []string{fixture.library.ID})
		if err != nil || len(summaries) != 1 || summaries[fixture.sceneID].LibraryID != fixture.library.ID {
			t.Fatalf("readable summaries = %#v, %v", summaries, err)
		}
		hidden, err := reader.SceneSummaries(ctx, []string{fixture.sceneID}, []string{fixture.other.ID})
		if err != nil || len(hidden) != 0 {
			t.Fatalf("summaries leaked an unreadable library: %#v, %v", hidden, err)
		}
	})
	t.Run("scene files", func(t *testing.T) {
		files, err := reader.SceneFiles(context.Background(), fixture.sceneID)
		if err != nil || len(files) != 1 || files[0].RenditionID != fixture.renditionID ||
			files[0].RelativePath != "set/scene.mp4" {
			t.Fatalf("scene files = %#v, %v", files, err)
		}
	})
}

func assertSceneView(t *testing.T, fixture catalogFixture, reader *catalogread.Reader) {
	t.Helper()
	view, err := reader.Scene(context.Background(), fixture.sceneID)
	if err != nil {
		t.Fatalf("read scene: %v", err)
	}
	if view.Graph.Scene.ID != fixture.sceneID || view.Graph.Library.ID != fixture.library.ID {
		t.Fatalf("scene graph = %#v", view.Graph)
	}
	if view.Cover.Status != "missing" || view.Cover.TargetKind != storage.ArtworkTargetScene ||
		view.Cover.Role != catalogread.SceneCoverRole {
		t.Fatalf("cover = %#v", view.Cover)
	}
	media := view.Rendition(fixture.renditionID)
	if len(media.SeekAssets) != len(catalogread.SeekAssetKinds) {
		t.Fatalf("seek slots = %#v", media.SeekAssets)
	}
	for index, kind := range catalogread.SeekAssetKinds {
		slot := media.SeekAssets[index]
		if slot.Type != string(kind) {
			t.Fatalf("seek slot %d type = %q, want %q", index, slot.Type, kind)
		}
		if kind == storage.SeekAssetFingerprint {
			if slot.ID == "" || slot.Status == catalogread.SeekAssetMissing || slot.LibraryID != fixture.library.ID {
				t.Fatalf("requested fingerprint was not attached: %#v", slot)
			}
			continue
		}
		if slot.ID != "" || slot.Status != catalogread.SeekAssetMissing {
			t.Fatalf("ungenerated %s slot = %#v", kind, slot)
		}
	}
	if len(media.TimedActions) != 1 || media.TimedActions[0].Axis != "stroke" ||
		media.TimedActions[0].RenditionID != fixture.renditionID || media.TimedActions[0].ActionCount != 2 {
		t.Fatalf("timed actions = %#v", media.TimedActions)
	}
	unknown := view.Rendition("not-in-scene")
	if len(unknown.SeekAssets) != len(catalogread.SeekAssetKinds) || unknown.TimedActions == nil {
		t.Fatalf("unknown rendition media = %#v", unknown)
	}
}

func assertEntityView(t *testing.T, fixture catalogFixture, reader *catalogread.Reader) {
	t.Helper()
	ctx := context.Background()
	create := func(name string) storage.CatalogEntity {
		entity, err := fixture.database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
			LibraryID: fixture.library.ID, Kind: storage.CatalogEntityPerformer, Name: name})
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		return entity
	}
	destination, source := create("Surviving performer"), create("Merged performer")
	if _, err := fixture.database.MergeCatalogEntities(ctx, destination.ID, source.ID, "duplicate"); err != nil {
		t.Fatalf("merge performers: %v", err)
	}
	direct, err := reader.Entity(ctx, fixture.library.ID, destination.ID, true)
	if err != nil || direct.Entity.ID != destination.ID {
		t.Fatalf("direct entity = %#v, %v", direct.Entity, err)
	}
	redirected, err := reader.Entity(ctx, fixture.library.ID, source.ID, true)
	if err != nil || redirected.Entity.ID != destination.ID {
		t.Fatalf("merged entity did not resolve to its destination: %#v, %v", redirected.Entity, err)
	}
	if _, err := reader.Entity(ctx, fixture.other.ID, destination.ID, true); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("entity crossed its library boundary: %v", err)
	}
	if _, err := reader.Entity(ctx, fixture.library.ID, "00000000-0000-4000-8000-000000000000", true); !errors.Is(err, storage.ErrCatalogEntityNotFound) {
		t.Fatalf("missing entity error = %v", err)
	}
}

func TestSceneReadFailsWhenAnyPartCannotBeRead(t *testing.T) {
	database := storagetest.Open(t)
	fixture := newCatalogFixture(t, database)
	broken := errors.New("storage unavailable")
	for name, store := range map[string]catalogread.Store{
		"artwork":       failingStore{Database: database, artworkErr: broken},
		"seek assets":   failingStore{Database: database, seekErr: broken},
		"timed actions": failingStore{Database: database, timedErr: broken},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := catalogread.New(store).Scene(context.Background(), fixture.sceneID)
			if !errors.Is(err, broken) {
				t.Fatalf("scene read hid a failed %s read: %v", name, err)
			}
		})
	}
	t.Run("scene removed during read", func(t *testing.T) {
		store := failingStore{Database: database, artworkErr: storage.ErrArtworkNotFound}
		if _, err := catalogread.New(store).Scene(context.Background(), fixture.sceneID); !errors.Is(err, storage.ErrSceneNotFound) {
			t.Fatalf("vanished scene error = %v", err)
		}
	})
}

func TestSceneReadBatchesRenditionReads(t *testing.T) {
	const renditionCount = 1201
	renditions := make([]storage.RenditionGraph, renditionCount)
	for index := range renditions {
		renditions[index] = storage.RenditionGraph{Rendition: storage.Rendition{ID: "rendition-" + strconv.Itoa(index)}}
	}
	store := &batchRecordingStore{graph: storage.CanonicalSceneGraph{
		Library: storage.Library{ID: "library-1"}, Scene: storage.Scene{ID: "scene-1", LibraryID: "library-1"},
		Editions: []storage.EditionGraph{{Presentations: []storage.PresentationGraph{{Renditions: renditions}}}},
	}}
	view, err := catalogread.New(store).Scene(context.Background(), "scene-1")
	if err != nil {
		t.Fatalf("read large scene: %v", err)
	}
	if len(store.batches) != 3 || store.batches[0] != 500 || store.batches[2] != 201 {
		t.Fatalf("rendition batches = %v", store.batches)
	}
	last := view.Rendition("rendition-1200")
	if last.SeekAssets[0].Status != string(storage.GeneratedAssetReady) || len(last.TimedActions) != 1 {
		t.Fatalf("last batch was not attached: %#v", last)
	}
}

type failingStore struct {
	*storage.Database
	artworkErr, seekErr, timedErr error
}

func (store failingStore) GetArtwork(ctx context.Context, libraryID string, kind storage.ArtworkTargetKind,
	targetID, role string) (storage.CatalogArtwork, error) {
	if store.artworkErr != nil {
		return storage.CatalogArtwork{}, store.artworkErr
	}
	return store.Database.GetArtwork(ctx, libraryID, kind, targetID, role)
}

func (store failingStore) ListRenditionsSeekAssets(ctx context.Context, libraryID string,
	ids []string) (map[string][]storage.GeneratedAsset, error) {
	if store.seekErr != nil {
		return nil, store.seekErr
	}
	return store.Database.ListRenditionsSeekAssets(ctx, libraryID, ids)
}

func (store failingStore) ListRenditionsTimedActions(ctx context.Context, libraryID string,
	ids []string) (map[string][]storage.TimedActionTrack, error) {
	if store.timedErr != nil {
		return nil, store.timedErr
	}
	return store.Database.ListRenditionsTimedActions(ctx, libraryID, ids)
}

type batchRecordingStore struct {
	catalogread.Store
	graph   storage.CanonicalSceneGraph
	batches []int
}

// SceneCoverWaits holds no cover in the recording store.
func (store *batchRecordingStore) SceneCoverWaits(context.Context, string,
	[]string) (map[string]storage.SceneCoverWait, error) {
	return map[string]storage.SceneCoverWait{}, nil
}

func (store *batchRecordingStore) GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error) {
	return store.graph, nil
}

func (store *batchRecordingStore) GetArtwork(context.Context, string, storage.ArtworkTargetKind, string,
	string) (storage.CatalogArtwork, error) {
	return storage.CatalogArtwork{Status: "missing"}, nil
}

func (store *batchRecordingStore) ListRenditionsSeekAssets(_ context.Context, _ string,
	ids []string) (map[string][]storage.GeneratedAsset, error) {
	if len(ids) > 500 {
		return nil, storage.ErrGeneratedAssetInvalid
	}
	store.batches = append(store.batches, len(ids))
	result := make(map[string][]storage.GeneratedAsset, len(ids))
	for _, id := range ids {
		result[id] = []storage.GeneratedAsset{{ID: id + "-preview", Type: string(storage.SeekAssetPreview),
			Status: string(storage.GeneratedAssetReady)}}
	}
	return result, nil
}

func (store *batchRecordingStore) ListRenditionsTimedActions(_ context.Context, _ string,
	ids []string) (map[string][]storage.TimedActionTrack, error) {
	if len(ids) > 500 {
		return nil, storage.ErrTimedActionInvalid
	}
	result := make(map[string][]storage.TimedActionTrack, len(ids))
	for _, id := range ids {
		result[id] = []storage.TimedActionTrack{{RenditionID: id, Axis: "stroke"}}
	}
	return result, nil
}

// newCatalogFixture scans one video with a funscript sidecar, so the scene has
// a bound timed-action track, and requests one seek asset for its rendition.
func newCatalogFixture(t *testing.T, database *storage.Database) catalogFixture {
	t.Helper()
	ctx := context.Background()
	suffix := strconv.FormatInt(time.Now().UnixNano(), 10)
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Catalog read " + suffix})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	other, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Other " + suffix})
	if err != nil {
		t.Fatalf("create other library: %v", err)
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
		t.Fatalf("run scan: %v", err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{
		{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "set/scene.funscript",
			SHA256: strings.Repeat("a", 64), Size: 48, ModifiedAt: now, ObservedAt: now,
			TimedAction: &storage.ObservedTimedAction{Axis: "stroke", DetectedVersion: "1.0",
				ParseStatus: "playable", ParserVersion: "funscript-v1", ActionCount: 2,
				FirstAtMS: 100, LastAtMS: 900, PositionMin: 0, PositionMax: 100,
				NormalizedActionsJSON: `[{"at":100,"pos":0},{"at":900,"pos":100}]`}},
		{ScanID: job.ID, LibraryID: library.ID, SourceID: source.ID, RelativePath: "set/scene.mp4",
			SHA256: strings.Repeat("c", 64), Size: 1024, ModifiedAt: now, ObservedAt: now},
	}); err != nil {
		t.Fatalf("commit observations: %v", err)
	}
	if _, err := database.CompleteScanJob(ctx, job.ID, library.ID, []string{source.ID},
		storage.ScanCounters{ObservedFiles: 2, HashedFiles: 2}); err != nil {
		t.Fatalf("complete scan: %v", err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatalf("claim inspection: %v", err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mp4",
		DurationMS: 1000, VideoCodec: "h264", Width: 1920, Height: 1080}); err != nil {
		t.Fatalf("complete inspection: %v", err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) != 1 {
		t.Fatalf("list scenes: %#v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatalf("get scene graph: %v", err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0]
	if _, _, _, err := database.RequestSeekAsset(ctx, library.ID, rendition.Rendition.BlobID, "fingerprint",
		storage.SeekAssetParameters{Kind: storage.SeekAssetFingerprint, RenditionID: rendition.Rendition.ID,
			IntervalMS: 10_000}); err != nil {
		t.Fatalf("request seek asset: %v", err)
	}
	return catalogFixture{database: database, library: library, other: other, sceneID: graph.Scene.ID,
		renditionID: rendition.Rendition.ID, blobID: rendition.Rendition.BlobID}
}
