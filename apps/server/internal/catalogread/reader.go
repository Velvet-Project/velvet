// Package catalogread assembles read-only catalog views for transport layers.
//
// A scene view joins the canonical scene graph with its cover artwork, the
// per-rendition seek assets, and the per-rendition timed-action tracks. An
// entity view resolves merged identities and scopes them to one library.
// Callers receive a complete view or an error: a part that cannot be read
// fails the whole read rather than being reported as missing, because the
// public scene contract has no way to tell "not generated" from "could not be
// read" and a false "missing" invites clients to regenerate work that exists.
package catalogread

import (
	"context"
	"errors"
	"fmt"
	"strconv"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Store is the storage surface the reader assembles views from.
type Store interface {
	GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
	GetArtwork(context.Context, string, storage.ArtworkTargetKind, string, string) (storage.CatalogArtwork, error)
	ListRenditionsSeekAssets(context.Context, string, []string) (map[string][]storage.GeneratedAsset, error)
	ListRenditionsTimedActions(context.Context, string, []string) (map[string][]storage.TimedActionTrack, error)
	SceneCoverWaits(context.Context, string, []string) (map[string]storage.SceneCoverWait, error)
	ListSceneSummaries(context.Context, []string, []string) ([]storage.Scene, error)
	CanonicalSceneIDs(context.Context, []string) (map[string]string, error)
	ResolveStashSceneAliases(context.Context, []string, []string) (map[string]string, error)
	ListSceneFileLocations(context.Context, string) ([]storage.SceneFileLocation, error)
	CatalogEntityLibrary(context.Context, string) (string, error)
	GetCatalogEntityGraph(context.Context, string) (storage.CatalogEntityGraph, error)
	GetCatalogEntityGraphWithoutScenes(context.Context, string) (storage.CatalogEntityGraph, error)
	ResolveMergedCatalogEntity(context.Context, string, string) (string, error)
}

// SceneCoverRole is the artwork role shown as a scene's cover.
const SceneCoverRole = "cover"

// renditionBatchSize bounds one storage read; storage rejects larger batches.
const renditionBatchSize = 500

// SeekAssetKinds lists the seek asset slots every rendition reports, in order.
var SeekAssetKinds = []storage.SeekAssetKind{storage.SeekAssetPreview, storage.SeekAssetSprite, storage.SeekAssetVTT,
	storage.SeekAssetFingerprint, storage.SeekAssetHeatmap, storage.SeekAssetVideo}

// SeekAssetMissing is the status of a seek asset slot with no generated asset.
const SeekAssetMissing = "missing"

// SceneView is one canonical scene with everything a scene page shows.
type SceneView struct {
	Graph storage.CanonicalSceneGraph
	// Cover is the scene's cover artwork binding; Status is "missing" when unbound.
	Cover storage.CatalogArtwork
	// CoverWait is set while the frame-cover gate holds the cover:
	// the scene shows a backup still.
	CoverWait  *storage.SceneCoverWait
	renditions map[string]RenditionMedia
}

// RenditionMedia is the derived media attached to one rendition.
type RenditionMedia struct {
	// SeekAssets has one entry per SeekAssetKinds, in that order. Kinds that
	// were never generated carry only Type and Status SeekAssetMissing.
	SeekAssets []storage.GeneratedAsset
	// TimedActions are the bound timed-action tracks, possibly empty.
	TimedActions []storage.TimedActionTrack
}

// Rendition returns the derived media for a rendition of this scene. A
// rendition the view does not know reports every seek slot as missing.
func (view SceneView) Rendition(renditionID string) RenditionMedia {
	if media, ok := view.renditions[renditionID]; ok {
		return media
	}
	return RenditionMedia{SeekAssets: seekAssetSlots(nil), TimedActions: []storage.TimedActionTrack{}}
}

// Reader assembles catalog views from one Store.
type Reader struct {
	store Store
}

// New returns a Reader over store.
func New(store Store) *Reader {
	return &Reader{store: store}
}

// Scene returns the assembled view of one scene. It returns
// storage.ErrSceneNotFound when the scene does not exist and a wrapped error
// when any part of the view cannot be read.
func (reader *Reader) Scene(ctx context.Context, sceneID string) (SceneView, error) {
	graph, err := reader.store.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil {
		return SceneView{}, err
	}
	cover, err := reader.store.GetArtwork(ctx, graph.Library.ID, storage.ArtworkTargetScene, graph.Scene.ID, SceneCoverRole)
	if errors.Is(err, storage.ErrArtworkNotFound) {
		// The scene disappeared between the graph read and the artwork read.
		return SceneView{}, storage.ErrSceneNotFound
	}
	if err != nil {
		return SceneView{}, fmt.Errorf("read scene cover artwork: %w", err)
	}
	renditionIDs := sceneRenditionIDs(graph)
	seekAssets := make(map[string][]storage.GeneratedAsset, len(renditionIDs))
	timedActions := make(map[string][]storage.TimedActionTrack, len(renditionIDs))
	for start := 0; start < len(renditionIDs); start += renditionBatchSize {
		batch := renditionIDs[start:min(start+renditionBatchSize, len(renditionIDs))]
		assets, seekErr := reader.store.ListRenditionsSeekAssets(ctx, graph.Library.ID, batch)
		if seekErr != nil {
			return SceneView{}, fmt.Errorf("read rendition seek assets: %w", seekErr)
		}
		for id, values := range assets {
			seekAssets[id] = values
		}
		tracks, timedErr := reader.store.ListRenditionsTimedActions(ctx, graph.Library.ID, batch)
		if timedErr != nil {
			return SceneView{}, fmt.Errorf("read rendition timed actions: %w", timedErr)
		}
		for id, values := range tracks {
			timedActions[id] = values
		}
	}
	waits, err := reader.store.SceneCoverWaits(ctx, graph.Library.ID, []string{graph.Scene.ID})
	if err != nil {
		return SceneView{}, fmt.Errorf("read scene cover wait: %w", err)
	}
	view := SceneView{Graph: graph, Cover: cover, renditions: make(map[string]RenditionMedia, len(renditionIDs))}
	if wait, held := waits[graph.Scene.ID]; held {
		view.CoverWait = &wait
	}
	for _, id := range renditionIDs {
		tracks := append([]storage.TimedActionTrack{}, timedActions[id]...)
		view.renditions[id] = RenditionMedia{SeekAssets: seekAssetSlots(seekAssets[id]), TimedActions: tracks}
	}
	return view, nil
}

// EntityByID resolves ownership before reading the entity, so a shared canonical
// identity needs no client-selected library. Merged links keep their original ownership.
func (reader *Reader) EntityByID(ctx context.Context, entityID string, withScenes bool) (storage.CatalogEntityGraph, error) {
	libraryID, err := reader.store.CatalogEntityLibrary(ctx, entityID)
	if err != nil {
		return storage.CatalogEntityGraph{}, err
	}
	return reader.Entity(ctx, libraryID, entityID, withScenes)
}

// Entity returns the graph of a catalog entity in libraryID. A merged source
// identity resolves to its surviving destination. It returns
// storage.ErrCatalogEntityNotFound when no such identity exists in the library.
// Without scenes, they are counted but not listed.
func (reader *Reader) Entity(ctx context.Context, libraryID, entityID string, withScenes bool) (storage.CatalogEntityGraph, error) {
	read := reader.store.GetCatalogEntityGraph
	if !withScenes {
		read = reader.store.GetCatalogEntityGraphWithoutScenes
	}
	graph, err := read(ctx, entityID)
	if errors.Is(err, storage.ErrCatalogEntityNotFound) {
		canonicalID, resolveErr := reader.store.ResolveMergedCatalogEntity(ctx, libraryID, entityID)
		if resolveErr != nil {
			return storage.CatalogEntityGraph{}, resolveErr
		}
		graph, err = read(ctx, canonicalID)
	}
	if err != nil {
		return storage.CatalogEntityGraph{}, err
	}
	if graph.Entity.LibraryID != libraryID {
		return storage.CatalogEntityGraph{}, storage.ErrCatalogEntityNotFound
	}
	return graph, nil
}

// SceneSummaries returns browse summaries for sceneIDs keyed by scene ID,
// keeping only scenes in one of libraryIDs. Missing scenes are omitted.
func (reader *Reader) SceneSummaries(ctx context.Context, sceneIDs, libraryIDs []string) (map[string]storage.Scene, error) {
	scenes, err := reader.store.ListSceneSummaries(ctx, sceneIDs, libraryIDs)
	if err != nil {
		return nil, err
	}
	allowed := make(map[string]bool, len(libraryIDs))
	for _, id := range libraryIDs {
		allowed[id] = true
	}
	result := make(map[string]storage.Scene, len(scenes))
	for _, scene := range scenes {
		if allowed[scene.LibraryID] {
			result[scene.ID] = scene
		}
	}
	return result, nil
}

// SceneSummaryMatches returns the current summary for each requested scene ID.
// Older viewing records can carry the numeric Stash alias used by old scene links.
func (reader *Reader) SceneSummaryMatches(ctx context.Context, requestedIDs, libraryIDs []string) (map[string]storage.Scene, error) {
	var stashIDs []string
	for _, id := range requestedIDs {
		if _, err := strconv.ParseUint(id, 10, 64); err == nil {
			stashIDs = append(stashIDs, id)
		}
	}
	aliases, err := reader.store.ResolveStashSceneAliases(ctx, stashIDs, libraryIDs)
	if err != nil {
		return nil, err
	}
	resolvedIDs := make([]string, len(requestedIDs))
	for i, id := range requestedIDs {
		resolvedIDs[i] = id
		if alias, found := aliases[id]; found {
			resolvedIDs[i] = alias
		}
	}
	canonical, err := reader.store.CanonicalSceneIDs(ctx, resolvedIDs)
	if err != nil {
		return nil, err
	}
	currentIDs := make([]string, 0, len(canonical))
	for _, id := range canonical {
		currentIDs = append(currentIDs, id)
	}
	scenes, err := reader.SceneSummaries(ctx, currentIDs, libraryIDs)
	if err != nil {
		return nil, err
	}
	matches := make(map[string]storage.Scene, len(requestedIDs))
	for i, requestedID := range requestedIDs {
		if scene, found := scenes[canonical[resolvedIDs[i]]]; found {
			matches[requestedID] = scene
		}
	}
	return matches, nil
}

// SceneFiles returns every file location backing a scene's renditions. It
// returns storage.ErrSceneNotFound when the scene does not exist.
func (reader *Reader) SceneFiles(ctx context.Context, sceneID string) ([]storage.SceneFileLocation, error) {
	return reader.store.ListSceneFileLocations(ctx, sceneID)
}

func sceneRenditionIDs(graph storage.CanonicalSceneGraph) []string {
	ids := make([]string, 0)
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				ids = append(ids, rendition.Rendition.ID)
			}
		}
	}
	return ids
}

func seekAssetSlots(assets []storage.GeneratedAsset) []storage.GeneratedAsset {
	byType := make(map[string]storage.GeneratedAsset, len(assets))
	for _, asset := range assets {
		byType[asset.Type] = asset
	}
	slots := make([]storage.GeneratedAsset, 0, len(SeekAssetKinds))
	for _, kind := range SeekAssetKinds {
		if asset, ok := byType[string(kind)]; ok {
			slots = append(slots, asset)
			continue
		}
		slots = append(slots, storage.GeneratedAsset{Type: string(kind), Status: SeekAssetMissing})
	}
	return slots
}
