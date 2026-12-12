package dedupe

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"sort"
	"strings"
	"time"
	"unicode"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const discoverySceneLimit = 5_000
const discoveryCandidateLimit = 10_000

type Repository interface {
	ListFilmSignatures(context.Context, string, int) ([]storage.DedupeSceneSignature, error)
	ListDedupeSceneSignatures(context.Context, string, int) ([]storage.DedupeSceneSignature, error)
	UpsertDedupeCandidate(context.Context, storage.UpsertDedupeCandidateParams) (storage.DedupeCandidate, error)
}

type Service struct{ repository Repository }

type DiscoveryResult struct {
	LibraryID      string    `json:"libraryId"`
	SceneCount     int       `json:"sceneCount"`
	CandidateCount int       `json:"candidateCount"`
	EvidenceCount  int       `json:"evidenceCount"`
	Truncated      bool      `json:"truncated"`
	CompletedAt    time.Time `json:"completedAt"`
}

func NewService(repository Repository) *Service { return &Service{repository: repository} }

func (service *Service) Discover(ctx context.Context, libraryID, actor string) (DiscoveryResult, error) {
	return service.discover(ctx, libraryID, actor, false)
}
func (service *Service) DiscoverFilms(ctx context.Context, libraryID, actor string) (DiscoveryResult, error) {
	return service.discover(ctx, libraryID, actor, true)
}
func (service *Service) discover(ctx context.Context, libraryID, actor string, films bool) (DiscoveryResult, error) {
	libraryID, actor = strings.TrimSpace(libraryID), strings.TrimSpace(actor)
	if libraryID == "" || actor == "" {
		return DiscoveryResult{}, fmt.Errorf("library and actor are required")
	}
	read := service.repository.ListDedupeSceneSignatures
	if films {
		read = service.repository.ListFilmSignatures
	}
	scenes, err := read(ctx, libraryID, discoverySceneLimit+1)
	if err != nil {
		return DiscoveryResult{}, fmt.Errorf("load dedupe discovery signatures: %w", err)
	}
	scenesTruncated := len(scenes) > discoverySceneLimit
	if scenesTruncated {
		scenes = scenes[:discoverySceneLimit]
	}
	observedAt := time.Now().UTC()
	result := DiscoveryResult{LibraryID: libraryID, SceneCount: len(scenes)}
	pairs, truncated := candidatePairs(scenes, discoveryCandidateLimit)
	result.Truncated = scenesTruncated || truncated
	for _, pair := range pairs {
		if err := ctx.Err(); err != nil {
			return DiscoveryResult{}, fmt.Errorf("discover dedupe candidates: %w", err)
		}
		params, matched := compareScenes(scenes[pair[0]], scenes[pair[1]], observedAt)
		if !matched {
			continue
		}
		params.LibraryID = libraryID
		if _, err := service.repository.UpsertDedupeCandidate(ctx, params); err != nil {
			return DiscoveryResult{}, fmt.Errorf("persist dedupe discovery candidate: %w", err)
		}
		result.CandidateCount++
		result.EvidenceCount += len(params.Evidence)
	}
	result.CompletedAt = time.Now().UTC()
	return result, nil
}

func comparisonTitle(scene storage.DedupeSceneSignature) string {
	title := normalizeTitle(scene.Title)
	if !scene.Film {
		return title
	}
	words := strings.FieldsFunc(strings.ToLower(scene.Title), func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsNumber(r) })
	for len(words) > 1 {
		switch words[len(words)-1] {
		case "4k", "uhd", "2160p", "1080p", "720p", "hdr", "hdr10", "hevc", "x264", "x265":
			words = words[:len(words)-1]
		default:
			return normalizeTitle(strings.Join(words, " "))
		}
	}
	return strings.Join(words, " ")
}

func candidatePairs(scenes []storage.DedupeSceneSignature, limit int) ([][2]int, bool) {
	groups := make(map[string][]int)
	for index, scene := range scenes {
		if title := comparisonTitle(scene); title != "" {
			groups["title\x00"+title] = append(groups["title\x00"+title], index)
		}
		seen := make(map[string]struct{})
		for _, rendition := range scene.Renditions {
			keys := []string{"blob\x00" + rendition.BlobID}
			if rendition.OSHash != "" {
				keys = append(keys, "oshash\x00"+rendition.OSHash)
			}
			if rendition.MD5 != "" {
				keys = append(keys, "md5\x00"+rendition.MD5)
			}
			for _, phash := range rendition.PHashes {
				keys = append(keys, "phash\x00"+phash.Version+"\x00"+phash.Value)
			}
			if rendition.VideoCodec != "" && rendition.Width > 0 && rendition.Height > 0 && rendition.DurationMS > 0 {
				bucket := rendition.DurationMS / 1_000
				for _, candidateBucket := range []int64{bucket - 1, bucket, bucket + 1} {
					if candidateBucket >= 0 {
						keys = append(keys, fmt.Sprintf("stream\x00%s\x00%s\x00%d\x00%d\x00%d", rendition.VideoCodec,
							rendition.AudioCodec, rendition.Width, rendition.Height, candidateBucket))
					}
				}
			}
			for _, key := range keys {
				if _, duplicate := seen[key]; !duplicate {
					groups[key] = append(groups[key], index)
					seen[key] = struct{}{}
				}
			}
		}
	}
	groupKeys := make([]string, 0, len(groups))
	for key := range groups {
		groupKeys = append(groupKeys, key)
	}
	sort.Strings(groupKeys)
	unique := make(map[string][2]int)
	truncated := false
groupsLoop:
	for _, key := range groupKeys {
		members := groups[key]
		for left := 0; left < len(members); left++ {
			for right := left + 1; right < len(members); right++ {
				first, second := members[left], members[right]
				if first > second {
					first, second = second, first
				}
				pairKey := fmt.Sprintf("%08d:%08d", first, second)
				if _, exists := unique[pairKey]; exists {
					continue
				}
				if len(unique) == limit {
					truncated = true
					break groupsLoop
				}
				unique[pairKey] = [2]int{first, second}
			}
		}
	}
	pairKeys := make([]string, 0, len(unique))
	for key := range unique {
		pairKeys = append(pairKeys, key)
	}
	sort.Strings(pairKeys)
	result := make([][2]int, len(pairKeys))
	for index, key := range pairKeys {
		result[index] = unique[key]
	}
	return result, truncated
}

func compareScenes(left, right storage.DedupeSceneSignature, observedAt time.Time) (storage.UpsertDedupeCandidateParams, bool) {
	params := storage.UpsertDedupeCandidateParams{LeftSceneID: left.SceneID, RightSceneID: right.SceneID}
	if exact := matchingExactBlob(left.Renditions, right.Renditions); exact != nil {
		params.SuggestedRelationship, params.Score = storage.DedupeRelationshipExactBytes, 1
		params.Evidence = []storage.DedupeEvidenceInput{evidence(storage.DedupeEvidenceExactBytes,
			"sha256", "1", 1, map[string]any{"sha256": exact.SHA256, "blobId": exact.BlobID}, observedAt)}
		return params, true
	}
	if match := matchingCompatibilityFingerprint(left.Renditions, right.Renditions); match != nil {
		params.SuggestedRelationship, params.Score = storage.DedupeRelationshipLogicalScene, match.score
		params.Evidence = []storage.DedupeEvidenceInput{evidence(match.kind, match.algorithm, match.version,
			match.score, map[string]any{"value": match.value, "durationDeltaMs": match.durationDeltaMS,
				"compatibilityOnly": true}, observedAt)}
		return params, true
	}
	leftTitle, rightTitle := comparisonTitle(left), comparisonTitle(right)
	bestLeft, bestRight, durationDelta := closestDurationPair(left.Renditions, right.Renditions)
	if left.Film && right.Film && leftTitle != "" && leftTitle == rightTitle && bestLeft != nil && bestLeft.DurationMS > 0 && bestRight.DurationMS > 0 && durationDelta > 30000 {
		params.SuggestedRelationship, params.Score = storage.DedupeRelationshipEdition, 0.6
		params.Evidence = []storage.DedupeEvidenceInput{evidence(storage.DedupeEvidenceTechnicalMetadata, "velvet-film-cut", "1", 0.6, map[string]any{"normalizedTitle": leftTitle, "durationDeltaMs": durationDelta, "leftHeight": bestLeft.Height, "rightHeight": bestRight.Height, "leftDurationMs": bestLeft.DurationMS, "rightDurationMs": bestRight.DurationMS}, observedAt)}
		return params, true
	}
	if bestLeft != nil && bestLeft.DurationMS > 0 && bestRight.DurationMS > 0 && durationDelta <= 1_000 && sameEncodedStreams(*bestLeft, *bestRight) {
		params.SuggestedRelationship, params.Score = storage.DedupeRelationshipLikelyRemux, 0.55
		params.Evidence = []storage.DedupeEvidenceInput{evidence(storage.DedupeEvidenceTechnicalMetadata,
			"velvet-stream-metadata", "1", 0.55, map[string]any{"durationDeltaMs": durationDelta,
				"videoCodec": bestLeft.VideoCodec, "audioCodec": bestLeft.AudioCodec,
				"width": bestLeft.Width, "height": bestLeft.Height, "containers": []string{bestLeft.Container, bestRight.Container}}, observedAt)}
		return params, true
	}
	if leftTitle != "" && leftTitle == rightTitle {
		if bestLeft != nil && bestLeft.DurationMS > 0 && bestRight.DurationMS > 0 {
			durationTolerance := int64(math.Max(5_000, float64(max64(bestLeft.DurationMS, bestRight.DurationMS))/20))
			if durationDelta <= durationTolerance && !sameEncodedStreams(*bestLeft, *bestRight) {
				params.SuggestedRelationship, params.Score = storage.DedupeRelationshipAlternateEncode, 0.78
				params.Evidence = []storage.DedupeEvidenceInput{
					evidence(storage.DedupeEvidenceNormalizedMetadata, "velvet-title-normalizer", "1", 0.9,
						map[string]any{"normalizedTitle": leftTitle}, observedAt),
					evidence(storage.DedupeEvidenceTechnicalMetadata, "velvet-rendition-comparison", "1", 0.72,
						map[string]any{"durationDeltaMs": durationDelta, "leftWidth": bestLeft.Width,
							"leftHeight": bestLeft.Height, "rightWidth": bestRight.Width, "rightHeight": bestRight.Height,
							"leftVideoCodec": bestLeft.VideoCodec, "rightVideoCodec": bestRight.VideoCodec}, observedAt),
				}
				return params, true
			}
		}
		observations := map[string]any{"normalizedTitle": leftTitle}
		if bestLeft != nil && bestLeft.DurationMS > 0 && bestRight.DurationMS > 0 {
			observations["durationDeltaMs"] = durationDelta
		}
		params.SuggestedRelationship, params.Score = storage.DedupeRelationshipLogicalScene, 0.6
		params.Evidence = []storage.DedupeEvidenceInput{evidence(storage.DedupeEvidenceNormalizedMetadata,
			"velvet-title-normalizer", "1", 0.6, observations, observedAt)}
		return params, true
	}
	return storage.UpsertDedupeCandidateParams{}, false
}

type compatibilityFingerprintMatch struct {
	kind            storage.DedupeEvidenceKind
	algorithm       string
	version         string
	value           string
	score           float64
	durationDeltaMS int64
}

func matchingCompatibilityFingerprint(left, right []storage.DedupeRenditionSignature) *compatibilityFingerprintMatch {
	for _, first := range left {
		for _, second := range right {
			delta := abs64(first.DurationMS - second.DurationMS)
			tolerance := int64(math.Max(2_000, float64(max64(first.DurationMS, second.DurationMS))/50))
			if first.DurationMS < 1 || second.DurationMS < 1 || delta > tolerance {
				continue
			}
			if phash, matched := sharedPHash(first.PHashes, second.PHashes); matched {
				return &compatibilityFingerprintMatch{kind: storage.DedupeEvidencePerceptualVideo,
					algorithm: string(storage.FingerprintStashVideoPHash), version: phash.Version,
					value: phash.Value, score: 0.94, durationDeltaMS: delta}
			}
			if first.OSHash != "" && first.OSHash == second.OSHash {
				return &compatibilityFingerprintMatch{kind: storage.DedupeEvidenceStreamIdentity,
					algorithm: string(storage.FingerprintOSHash), version: storage.FingerprintOSHashVersion,
					value: first.OSHash, score: 0.9, durationDeltaMS: delta}
			}
			if first.MD5 != "" && first.MD5 == second.MD5 {
				return &compatibilityFingerprintMatch{kind: storage.DedupeEvidenceStreamIdentity,
					algorithm: string(storage.FingerprintMD5), version: storage.FingerprintMD5Version,
					value: first.MD5, score: 0.9, durationDeltaMS: delta}
			}
		}
	}
	return nil
}

// sharedPHash compares two renditions' pHashes at the newest recipe both have.
// Values of different recipes are never compared, and an older recipe never
// overrules a newer one both renditions hold.
func sharedPHash(left, right []storage.DedupePHash) (storage.DedupePHash, bool) {
	for _, first := range left {
		for _, second := range right {
			if first.Version == second.Version {
				return first, first.Value != "" && first.Value == second.Value
			}
		}
	}
	return storage.DedupePHash{}, false
}

func matchingExactBlob(left, right []storage.DedupeRenditionSignature) *storage.DedupeRenditionSignature {
	byBlob := make(map[string]storage.DedupeRenditionSignature, len(left))
	for _, rendition := range left {
		byBlob[rendition.BlobID] = rendition
	}
	for _, rendition := range right {
		if match, found := byBlob[rendition.BlobID]; found && match.SHA256 == rendition.SHA256 {
			return &match
		}
	}
	return nil
}

func closestDurationPair(left, right []storage.DedupeRenditionSignature) (*storage.DedupeRenditionSignature, *storage.DedupeRenditionSignature, int64) {
	var leftMatch, rightMatch *storage.DedupeRenditionSignature
	bestDelta := int64(math.MaxInt64)
	for leftIndex := range left {
		for rightIndex := range right {
			delta := abs64(left[leftIndex].DurationMS - right[rightIndex].DurationMS)
			if delta < bestDelta {
				leftMatch, rightMatch, bestDelta = &left[leftIndex], &right[rightIndex], delta
			}
		}
	}
	return leftMatch, rightMatch, bestDelta
}

func sameEncodedStreams(left, right storage.DedupeRenditionSignature) bool {
	return left.VideoCodec != "" && left.VideoCodec == right.VideoCodec && left.AudioCodec == right.AudioCodec &&
		left.Width == right.Width && left.Height == right.Height
}

func normalizeTitle(value string) string {
	words := strings.FieldsFunc(strings.ToLower(value), func(character rune) bool {
		return !unicode.IsLetter(character) && !unicode.IsNumber(character)
	})
	sort.Strings(words)
	return strings.Join(words, " ")
}

func evidence(kind storage.DedupeEvidenceKind, algorithm, version string, score float64, observations any, observedAt time.Time) storage.DedupeEvidenceInput {
	encoded, _ := json.Marshal(observations)
	return storage.DedupeEvidenceInput{Kind: kind, Algorithm: algorithm, AlgorithmVersion: version,
		Score: score, ObservationsJSON: encoded, ObservedAt: observedAt}
}

func abs64(value int64) int64 {
	if value < 0 {
		return -value
	}
	return value
}

func max64(left, right int64) int64 {
	if left > right {
		return left
	}
	return right
}
