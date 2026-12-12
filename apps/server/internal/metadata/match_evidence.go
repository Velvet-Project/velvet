package metadata

import (
	"context"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// MatchEvidenceStore is what match evidence reads: the scene and its
// processing stages, and the paths, studios and fingerprints the run's
// request step reads.
type MatchEvidenceStore interface {
	GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
	GetSceneProcessingStatus(context.Context, string, string) (storage.SceneProcessingStatus, error)
	ListSceneMediaFingerprints(context.Context, string, int) ([]storage.MediaFingerprint, error)
	SceneAliasDetails(context.Context, string) (storage.ProviderAliasDetails, error)
	sceneHintReads
}

// matchEvidenceFingerprintLimit bounds the fingerprints evidence lists, as
// the run's fingerprint read does.
const matchEvidenceFingerprintLimit = 64

// MatchEvidence shows an operator what a stash-box run would send for a
// scene. It builds the hints with the run's own
// request step, so the two cannot drift apart.
type MatchEvidence struct {
	store MatchEvidenceStore
}

// NewMatchEvidence builds match evidence over store.
func NewMatchEvidence(store MatchEvidenceStore) *MatchEvidence {
	return &MatchEvidence{store: store}
}

// SceneMatchEvidence is a scene's match evidence. It carries no absolute
// source path and no fingerprint value: folder paths are source-relative.
type SceneMatchEvidence struct {
	Processing     storage.SceneProcessingStatus
	TitleHints     []string
	StudioHints    []string
	FolderPaths    []string
	PathStashDBIDs []string
	Fingerprints   []FingerprintEvidence
	// AliasDetails says what each of the scene's provider IDs is.
	AliasDetails storage.ProviderAliasDetails
}

// FingerprintEvidence names a stored fingerprint without its value.
type FingerprintEvidence struct {
	Algorithm        string
	AlgorithmVersion string
	DurationMS       int64
	ObservedAt       time.Time
}

// Scene returns the match evidence of a scene in libraryID. A scene in
// another library is storage.ErrSceneNotFound.
func (evidence *MatchEvidence) Scene(ctx context.Context, libraryID, sceneID string) (SceneMatchEvidence, error) {
	scene, err := evidence.store.GetCanonicalSceneGraph(ctx, sceneID)
	if err == nil && scene.Scene.LibraryID != libraryID {
		err = storage.ErrSceneNotFound
	}
	if err != nil {
		return SceneMatchEvidence{}, err
	}
	// The hints an unidentified, unsearched scene is sent with.
	entity := sceneRunEntity(scene, "")
	if err := addSceneMatchHints(ctx, evidence.store, &entity, false, scene.Scene.ContentType == "film"); err != nil {
		return SceneMatchEvidence{}, err
	}
	paths, err := evidence.store.ListSceneMetadataMatchPaths(ctx, sceneID, sceneMatchPathLimit)
	if err != nil {
		return SceneMatchEvidence{}, err
	}
	fingerprints, err := evidence.store.ListSceneMediaFingerprints(ctx, sceneID, matchEvidenceFingerprintLimit)
	if err != nil {
		return SceneMatchEvidence{}, err
	}
	processing, err := evidence.store.GetSceneProcessingStatus(ctx, libraryID, sceneID)
	if err != nil {
		return SceneMatchEvidence{}, err
	}
	aliasDetails, err := evidence.store.SceneAliasDetails(ctx, sceneID)
	if err != nil {
		return SceneMatchEvidence{}, err
	}
	result := SceneMatchEvidence{
		Processing:     processing,
		TitleHints:     nonNil(entity.TitleHints),
		StudioHints:    nonNil(entity.StudioHints),
		FolderPaths:    sourceRelativeFolderPaths(paths),
		PathStashDBIDs: DeriveScenePathStashDBIDs(paths),
		Fingerprints:   make([]FingerprintEvidence, 0, len(fingerprints)),
		AliasDetails:   aliasDetails,
	}
	for _, fingerprint := range fingerprints {
		result.Fingerprints = append(result.Fingerprints, FingerprintEvidence{
			Algorithm: string(fingerprint.Algorithm), AlgorithmVersion: fingerprint.AlgorithmVersion,
			DurationMS: fingerprint.DurationMS, ObservedAt: fingerprint.ObservedAt,
		})
	}
	return result, nil
}

// sourceRelativeFolderPaths normalizes separators and drops empty and
// repeated paths.
func sourceRelativeFolderPaths(paths []string) []string {
	folderPaths := make([]string, 0, len(paths))
	seen := make(map[string]struct{}, len(paths))
	for _, relativePath := range paths {
		filePath := strings.Trim(strings.ReplaceAll(relativePath, "\\", "/"), "/")
		if filePath == "" || filePath == "." {
			continue
		}
		if _, exists := seen[filePath]; exists {
			continue
		}
		seen[filePath] = struct{}{}
		folderPaths = append(folderPaths, filePath)
	}
	return folderPaths
}

// nonNil keeps an empty hint list an empty JSON array.
func nonNil(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}
