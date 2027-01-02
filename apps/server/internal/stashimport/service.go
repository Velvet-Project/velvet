package stashimport

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	maxArchiveBytes  = 64 << 20
	maxArchiveFiles  = 100_000
	maxEntryBytes    = 8 << 20
	maxExpandedBytes = 256 << 20
)

// supportedStashVersions are the releases whose GraphQL and export fields read
// here were compared with each other. Add a release only after the same check.
var supportedStashVersions = []string{"v0.31.1", "v0.32.0", "v0.32.1"}

// SupportedVersions lists the Stash releases an import accepts, oldest first.
func SupportedVersions() []string { return slices.Clone(supportedStashVersions) }

// UnsupportedVersionError names a Stash release an import does not accept.
type UnsupportedVersionError struct{ Found string }

func (err *UnsupportedVersionError) Error() string {
	return fmt.Sprintf("%v: accept %s, received %q", ErrUnsupportedVersion, strings.Join(supportedStashVersions, ", "), err.Found)
}

func (err *UnsupportedVersionError) Unwrap() error { return ErrUnsupportedVersion }

func requireSupportedVersion(version string) error {
	if !slices.Contains(supportedStashVersions, version) {
		return &UnsupportedVersionError{Found: version}
	}
	return nil
}

var (
	ErrInvalidExport       = errors.New("invalid Stash export")
	ErrUnsupportedVersion  = errors.New("unsupported Stash export version")
	ErrVerificationPending = errors.New("Stash import is waiting for file verification")
)

const (
	pendingVerificationReason = "target path is discovered but byte verification is still pending"
	untitledSceneReason       = "scene has no title in Stash"
	unreadMarkersReason       = "markers are not read over a connection"
)

type Catalog interface {
	FindMigrationFileInventory(context.Context, string, []storage.FileLocationLookup) ([]storage.MigrationFileInventory, error)
	GetPortableBlobReference(context.Context, string) (storage.PortableCatalogBlob, error)
	ImportPortableCatalog(context.Context, string, storage.PortableCatalogSnapshot,
		storage.PortableCatalogImportOptions) (storage.PortableCatalogImportResult, error)
}

type Service struct {
	catalog    Catalog
	httpClient *http.Client
}

func NewService(catalog Catalog) *Service {
	return NewServiceWithHTTPClient(catalog, &http.Client{Timeout: connectionTimeout,
		CheckRedirect: func(_ *http.Request, _ []*http.Request) error { return http.ErrUseLastResponse }})
}

func NewServiceWithHTTPClient(catalog Catalog, client *http.Client) *Service {
	return &Service{catalog: catalog, httpClient: client}
}

type Request struct {
	LibraryID      string            `json:"libraryId"`
	DeploymentKey  string            `json:"deploymentKey"`
	Archive        []byte            `json:"-"`
	SourceRemap    map[string]string `json:"sourceRemap"`
	PathRemap      map[string]string `json:"pathRemap"`
	ExpectedDigest string            `json:"expectedDigest,omitempty"`
}

type Action struct {
	Kind   string `json:"kind"`
	Source string `json:"source"`
	Target string `json:"target"`
	Reason string `json:"reason"`
	// count is how many records one action stands for; 0 is one.
	count int
}

type Plan struct {
	SourceVersion string                          `json:"sourceVersion"`
	Digest        string                          `json:"digest"`
	Creates       []Action                        `json:"creates"`
	Associations  []Action                        `json:"associations"`
	Remaps        []Action                        `json:"remaps"`
	Ambiguities   []Action                        `json:"ambiguities"`
	Exclusions    []Action                        `json:"exclusions"`
	Unsupported   []Action                        `json:"unsupported"`
	Snapshot      storage.PortableCatalogSnapshot `json:"snapshot"`
}

type manifest struct {
	StashVersion string            `json:"stashVersion"`
	LocalIDs     map[string]string `json:"localIds"`
}

type stashID struct {
	Endpoint string `json:"endpoint"`
	StashID  string `json:"stash_id"`
}

type entityJSON struct {
	Name           string         `json:"name"`
	Disambiguation string         `json:"disambiguation"`
	Details        string         `json:"details"`
	ParentStudio   string         `json:"parent_studio"`
	Aliases        []string       `json:"aliases"`
	StashIDs       []stashID      `json:"stash_ids"`
	CustomFields   map[string]any `json:"custom_fields"`
}

type markerJSON struct {
	Title      string   `json:"title"`
	Seconds    string   `json:"seconds"`
	EndSeconds string   `json:"end_seconds"`
	PrimaryTag string   `json:"primary_tag"`
	Tags       []string `json:"tags"`
}

type sceneFileJSON struct {
	Duration   string `json:"duration"`
	VideoCodec string `json:"video_codec"`
	AudioCodec string `json:"audio_codec"`
	Format     string `json:"format"`
	Width      int64  `json:"width"`
	Height     int64  `json:"height"`
	Bitrate    int64  `json:"bitrate"`
}

type sceneJSON struct {
	Title        string         `json:"title"`
	Details      string         `json:"details"`
	Studio       string         `json:"studio"`
	Performers   []string       `json:"performers"`
	Tags         []string       `json:"tags"`
	Files        []string       `json:"files"`
	Cover        string         `json:"cover"`
	URLs         []string       `json:"urls"`
	StashIDs     []stashID      `json:"stash_ids"`
	Markers      []markerJSON   `json:"markers"`
	CustomFields map[string]any `json:"custom_fields"`
	File         sceneFileJSON  `json:"file"`
}

type parsedExport struct {
	manifest manifest
	entries  map[string][]byte
	entities map[storage.CatalogEntityKind]map[string][]namedEntity
	scenes   []namedScene
	sidecars []string
	config   []byte
	ignored  []string
	// untitled are scenes left out because Stash has no title for them; unreadMarkers is how many
	// markers a connection does not read.
	untitled      []string
	unreadMarkers int
}

type namedEntity struct {
	file string
	data entityJSON
}

type namedScene struct {
	file string
	data sceneJSON
}

type fileJSON struct {
	Path string `json:"path"`
}

func (service *Service) Plan(ctx context.Context, request Request) (Plan, error) {
	request.LibraryID, request.DeploymentKey = strings.TrimSpace(request.LibraryID), strings.TrimSpace(request.DeploymentKey)
	if request.LibraryID == "" || request.DeploymentKey == "" || len(request.DeploymentKey) > 80 || service.catalog == nil {
		return Plan{}, fmt.Errorf("%w: library, deployment key, and catalog are required", ErrInvalidExport)
	}
	parsed, digest, err := parseArchive(request.Archive)
	if err != nil {
		return Plan{}, err
	}
	plan, err := service.planParsed(ctx, request, parsed, digest)
	if err != nil {
		return Plan{}, err
	}
	plan.Digest, err = archivePlanDigest(request, digest, plan)
	if err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func archivePlanDigest(request Request, sourceDigest string, plan Plan) (string, error) {
	plan.Digest = ""
	payload := struct {
		LibraryID     string            `json:"libraryId"`
		DeploymentKey string            `json:"deploymentKey"`
		SourceDigest  string            `json:"sourceDigest"`
		SourceRemap   map[string]string `json:"sourceRemap"`
		PathRemap     map[string]string `json:"pathRemap"`
		Plan          Plan              `json:"plan"`
	}{request.LibraryID, request.DeploymentKey, sourceDigest, request.SourceRemap, request.PathRemap, plan}
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(payload); err != nil {
		return "", fmt.Errorf("digest Stash archive plan: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func (service *Service) planParsed(ctx context.Context, request Request, parsed parsedExport, digest string) (Plan, error) {
	lookups := migrationFileLookups(request, parsed)
	locations, err := service.catalog.FindMigrationFileInventory(ctx, request.LibraryID, lookups)
	if err != nil {
		return Plan{}, fmt.Errorf("find target file inventory: %w", err)
	}
	plan := Plan{SourceVersion: parsed.manifest.StashVersion, Digest: digest, Creates: []Action{},
		Associations: []Action{}, Remaps: []Action{}, Ambiguities: []Action{}, Exclusions: []Action{},
		Unsupported: []Action{}}
	snapshot := storage.PortableCatalogSnapshot{Images: storage.ImageGallerySnapshot{Version: 1,
		Images: []storage.PortableImage{}, Galleries: []storage.PortableGallery{}},
		Blobs: []storage.PortableCatalogBlob{}, Sources: []storage.PortableCatalogSource{},
		Locations: []storage.PortableCatalogLocation{}, Scenes: []storage.PortableCatalogScene{},
		Entities: []storage.PortableCatalogEntity{}, Relationships: []storage.PortableCatalogRelationship{},
		GroupMemberships: []storage.PortableGroupMembership{}, Markers: []storage.PortableCatalogMarker{},
		DedupeDecisions: []storage.PortableDedupeDecision{}, UserReferences: []storage.PortableCatalogUserReference{},
		GeneratedAssets: []storage.PortableGeneratedAssetReference{}}

	entityIDs := service.buildEntities(request, parsed, &snapshot, &plan)
	locationIndex := make(map[string][]storage.MigrationFileInventory)
	for _, location := range locations {
		locationIndex[location.SourceID+"\x00"+path.Clean(strings.ReplaceAll(location.RelativePath, "\\", "/"))] =
			append(locationIndex[location.SourceID+"\x00"+path.Clean(strings.ReplaceAll(location.RelativePath, "\\", "/"))], location)
	}
	blobSeen := map[string]struct{}{}
	for _, scene := range parsed.scenes {
		service.buildScene(ctx, request, parsed, scene, entityIDs, locationIndex, &snapshot, &plan, blobSeen)
	}
	for _, untitled := range parsed.untitled {
		plan.Exclusions = append(plan.Exclusions, Action{Kind: "untitled_scene", Source: untitled, Reason: untitledSceneReason})
	}
	if parsed.unreadMarkers > 0 {
		plan.Exclusions = append(plan.Exclusions, Action{Kind: "marker", Reason: unreadMarkersReason, count: parsed.unreadMarkers})
	}
	for _, sidecar := range parsed.sidecars {
		plan.Associations = append(plan.Associations, Action{Kind: "sidecar", Source: sidecar,
			Target: "scanner-discovery", Reason: "sidecar remains source-owned and will bind to the matched rendition during scan"})
	}
	for _, ignored := range parsed.ignored {
		plan.Unsupported = append(plan.Unsupported, Action{Kind: "export_record", Source: ignored,
			Target: "manual-review", Reason: "record type is preserved in the immutable archive but has no canonical importer yet"})
	}
	if len(parsed.config) != 0 {
		plan.Associations = append(plan.Associations, Action{Kind: "configuration", Source: "config.yml",
			Target: "path-remap", Reason: "configuration was inspected only for source path planning"})
	}
	snapshot, err = storage.FinalizePortableCatalog(snapshot)
	if err != nil {
		return Plan{}, err
	}
	plan.Snapshot = snapshot
	sortPlan(&plan)
	return plan, nil
}

func migrationFileLookups(request Request, parsed parsedExport) []storage.FileLocationLookup {
	seen := map[string]struct{}{}
	lookups := []storage.FileLocationLookup{}
	for _, scene := range parsed.scenes {
		for _, oldPath := range scene.data.Files {
			sourceID, relativePath, ok := remapSourcePath(oldPath, request.SourceRemap, request.PathRemap)
			if !ok {
				continue
			}
			key := sourceID + "\x00" + relativePath
			if _, found := seen[key]; found {
				continue
			}
			seen[key] = struct{}{}
			lookups = append(lookups, storage.FileLocationLookup{SourceID: sourceID, RelativePath: relativePath})
		}
	}
	sort.Slice(lookups, func(left, right int) bool {
		if lookups[left].SourceID != lookups[right].SourceID {
			return lookups[left].SourceID < lookups[right].SourceID
		}
		return lookups[left].RelativePath < lookups[right].RelativePath
	})
	return lookups
}

func (service *Service) Import(ctx context.Context, request Request) (storage.PortableCatalogImportResult, error) {
	plan, err := service.Plan(ctx, request)
	if err != nil {
		return storage.PortableCatalogImportResult{}, err
	}
	expected := strings.TrimSpace(request.ExpectedDigest)
	if len(expected) != sha256.Size*2 || subtle.ConstantTimeCompare([]byte(expected), []byte(plan.Digest)) != 1 {
		return storage.PortableCatalogImportResult{}, ErrStashPreviewChanged
	}
	if pendingVerificationCount(plan) != 0 {
		return storage.PortableCatalogImportResult{}, ErrVerificationPending
	}
	// Stash has no discovery state to keep, so the import enrolls imported
	// scenes with the library's discovery providers.
	return service.catalog.ImportPortableCatalog(ctx, request.LibraryID, plan.Snapshot, storage.PortableCatalogImportOptions{
		EnrollSceneDiscovery: true,
	})
}

func parseArchive(archive []byte) (parsedExport, string, error) {
	if len(archive) == 0 || len(archive) > maxArchiveBytes {
		return parsedExport{}, "", fmt.Errorf("%w: archive size is outside the 64 MiB limit", ErrInvalidExport)
	}
	reader, err := zip.NewReader(bytes.NewReader(archive), int64(len(archive)))
	if err != nil {
		return parsedExport{}, "", fmt.Errorf("%w: only the read-only JSON export archive is accepted", ErrInvalidExport)
	}
	if len(reader.File) > maxArchiveFiles {
		return parsedExport{}, "", fmt.Errorf("%w: archive contains too many entries", ErrInvalidExport)
	}
	parsed := parsedExport{entries: map[string][]byte{}, entities: map[storage.CatalogEntityKind]map[string][]namedEntity{}}
	for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio,
		storage.CatalogEntityTag, storage.CatalogEntityGroup} {
		parsed.entities[kind] = map[string][]namedEntity{}
	}
	var expanded uint64
	for _, file := range reader.File {
		name := path.Clean(strings.ReplaceAll(file.Name, "\\", "/"))
		if name == "." || name == ".." || strings.HasPrefix(name, "../") || file.FileInfo().IsDir() {
			continue
		}
		if file.UncompressedSize64 > maxEntryBytes {
			return parsedExport{}, "", fmt.Errorf("%w: %s exceeds the entry limit", ErrInvalidExport, name)
		}
		expanded += file.UncompressedSize64
		if expanded > maxExpandedBytes {
			return parsedExport{}, "", fmt.Errorf("%w: expanded archive exceeds the 256 MiB limit", ErrInvalidExport)
		}
		stream, err := file.Open()
		if err != nil {
			return parsedExport{}, "", fmt.Errorf("open Stash export entry: %w", err)
		}
		data, err := io.ReadAll(io.LimitReader(stream, maxEntryBytes+1))
		_ = stream.Close()
		if err != nil || len(data) > maxEntryBytes {
			return parsedExport{}, "", fmt.Errorf("%w: read bounded entry %s", ErrInvalidExport, name)
		}
		parsed.entries[name] = data
	}
	manifestBytes, ok := parsed.entries["velvet-manifest.json"]
	if !ok || json.Unmarshal(manifestBytes, &parsed.manifest) != nil {
		return parsedExport{}, "", fmt.Errorf("%w: velvet-manifest.json is required", ErrInvalidExport)
	}
	// The manifest is written by hand, so the "v" may be missing.
	parsed.manifest.StashVersion = normalizeStashVersion(parsed.manifest.StashVersion)
	if err := requireSupportedVersion(parsed.manifest.StashVersion); err != nil {
		return parsedExport{}, "", err
	}
	for name, data := range parsed.entries {
		switch {
		case strings.HasPrefix(name, "scenes/") && strings.HasSuffix(name, ".json"):
			var scene sceneJSON
			if err := json.Unmarshal(data, &scene); err != nil {
				return parsedExport{}, "", fmt.Errorf("%w: invalid scene %s", ErrInvalidExport, name)
			}
			if strings.TrimSpace(scene.Title) == "" {
				parsed.untitled = append(parsed.untitled, untitledSceneName(name, scene))
				continue
			}
			parsed.scenes = append(parsed.scenes, namedScene{file: name, data: scene})
		case strings.HasPrefix(name, "performers/") && strings.HasSuffix(name, ".json"):
			parseEntityEntry(parsed.entities[storage.CatalogEntityPerformer], name, data)
		case strings.HasPrefix(name, "studios/") && strings.HasSuffix(name, ".json"):
			parseEntityEntry(parsed.entities[storage.CatalogEntityStudio], name, data)
		case strings.HasPrefix(name, "tags/") && strings.HasSuffix(name, ".json"):
			parseEntityEntry(parsed.entities[storage.CatalogEntityTag], name, data)
		case strings.HasPrefix(name, "movies/") && strings.HasSuffix(name, ".json"):
			parseEntityEntry(parsed.entities[storage.CatalogEntityGroup], name, data)
		case strings.HasPrefix(name, "files/") && strings.HasSuffix(name, ".json"):
			var file fileJSON
			if json.Unmarshal(data, &file) == nil && strings.HasSuffix(strings.ToLower(file.Path), ".funscript") {
				parsed.sidecars = append(parsed.sidecars, file.Path)
			}
		case strings.HasPrefix(name, "images/"), strings.HasPrefix(name, "galleries/"),
			strings.HasPrefix(name, "saved_filters/"):
			parsed.ignored = append(parsed.ignored, name)
		case name == "config.yml":
			parsed.config = data
		}
	}
	digest := sha256.Sum256(archive)
	return parsed, hex.EncodeToString(digest[:]), nil
}

func parseEntityEntry(destination map[string][]namedEntity, name string, data []byte) {
	var entity entityJSON
	if json.Unmarshal(data, &entity) != nil || strings.TrimSpace(entity.Name) == "" {
		return
	}
	key := strings.ToLower(strings.TrimSpace(entity.Name))
	destination[key] = append(destination[key], namedEntity{file: name, data: entity})
}

func (service *Service) buildEntities(request Request, parsed parsedExport, snapshot *storage.PortableCatalogSnapshot,
	plan *Plan) map[storage.CatalogEntityKind]map[string]string {
	result := map[storage.CatalogEntityKind]map[string]string{}
	for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio,
		storage.CatalogEntityTag, storage.CatalogEntityGroup} {
		result[kind] = map[string]string{}
		keys := make([]string, 0, len(parsed.entities[kind]))
		for key := range parsed.entities[kind] {
			keys = append(keys, key)
		}
		sort.Strings(keys)
		for _, key := range keys {
			matches := parsed.entities[kind][key]
			sort.Slice(matches, func(i, j int) bool {
				leftMapped, rightMapped := parsed.manifest.LocalIDs[matches[i].file] != "", parsed.manifest.LocalIDs[matches[j].file] != ""
				if leftMapped != rightMapped {
					return leftMapped
				}
				return matches[i].file < matches[j].file
			})
			chosen := matches[0]
			if len(matches) > 1 {
				plan.Ambiguities = append(plan.Ambiguities, Action{Kind: string(kind), Source: key,
					Target: chosen.file, Reason: "duplicate normalized name; deterministic first export record selected"})
			}
			localID := parsed.manifest.LocalIDs[chosen.file]
			identityKey := chosen.file
			if localID != "" {
				identityKey = localID
			}
			id := deterministicUUID(request.DeploymentKey + "\x00" + string(kind) + "\x00" + identityKey)
			result[kind][key] = id
			aliases := []storage.CatalogEntityAlias{}
			if localID != "" {
				aliases = append(aliases, storage.CatalogEntityAlias{Namespace: legacyNamespace(request.DeploymentKey, string(kind)),
					ExternalID: localID, EntityID: id, CreatedAt: epochTime()})
			}
			for _, external := range chosen.data.StashIDs {
				if external.StashID != "" {
					aliases = append(aliases, storage.CatalogEntityAlias{Namespace: externalNamespace(external.Endpoint, string(kind)),
						ExternalID: external.StashID, EntityID: id, CreatedAt: epochTime()})
				}
			}
			claims := []storage.MetadataClaim{}
			if chosen.data.Details != "" {
				claimID := deterministicUUID(id + "\x00details")
				value, _ := json.Marshal(chosen.data.Details)
				claims = append(claims, storage.MetadataClaim{ID: claimID, EntityID: id, Field: "description",
					Provider: "stash-json-export", ProviderVersion: parsed.manifest.StashVersion, ValueJSON: value,
					EvidenceJSON: json.RawMessage(`{"origin":"pinned-json-export"}`), Confidence: 1,
					Authority: 10, ObservedAt: epochTime(), CreatedAt: epochTime()})
			}
			snapshot.Entities = append(snapshot.Entities, storage.PortableCatalogEntity{Entity: storage.CatalogEntity{
				ID: id, LibraryID: request.LibraryID, Name: chosen.data.Name, Description: chosen.data.Details, Kind: kind,
				CreatedAt: epochTime(), UpdatedAt: epochTime()}, Aliases: aliases, Claims: claims})
			plan.Creates = append(plan.Creates, Action{Kind: string(kind), Source: chosen.file, Target: id,
				Reason: "create canonical entity with namespaced aliases and provenance"})
			for field := range chosen.data.CustomFields {
				plan.Unsupported = append(plan.Unsupported, Action{Kind: "custom_field", Source: field, Target: id,
					Reason: "untyped custom value retained only in the immutable source export"})
			}
		}
	}
	// All identities must exist before resolving parent names, including parents
	// that sort after their children in an export.
	for index := range snapshot.Entities {
		entity := &snapshot.Entities[index].Entity
		if entity.Kind != storage.CatalogEntityStudio {
			continue
		}
		key := strings.ToLower(strings.TrimSpace(entity.Name))
		matches := parsed.entities[storage.CatalogEntityStudio][key]
		if len(matches) == 0 {
			continue
		}
		parentName := strings.ToLower(strings.TrimSpace(matches[0].data.ParentStudio))
		if parentName == "" {
			continue
		}
		parentID, found := result[storage.CatalogEntityStudio][parentName]
		if !found || parentID == entity.ID {
			plan.Ambiguities = append(plan.Ambiguities, Action{Kind: "studio_parent", Source: matches[0].file, Target: entity.ID, Reason: "parent studio is missing or refers to itself"})
			continue
		}
		// Reject export cycles before importing the portable snapshot.
		seen := map[string]bool{key: true}
		cursor := parentName
		cyclic := false
		for cursor != "" {
			if seen[cursor] {
				cyclic = true
				break
			}
			seen[cursor] = true
			candidate := parsed.entities[storage.CatalogEntityStudio][cursor]
			if len(candidate) == 0 {
				break
			}
			cursor = strings.ToLower(strings.TrimSpace(candidate[0].data.ParentStudio))
		}
		if cyclic {
			plan.Ambiguities = append(plan.Ambiguities, Action{Kind: "studio_parent", Source: matches[0].file, Target: entity.ID, Reason: "studio hierarchy contains a cycle"})
			continue
		}
		entity.ParentID = &parentID
	}

	return result
}

func (service *Service) buildScene(ctx context.Context, request Request, parsed parsedExport, scene namedScene,
	entityIDs map[storage.CatalogEntityKind]map[string]string, locations map[string][]storage.MigrationFileInventory,
	snapshot *storage.PortableCatalogSnapshot, plan *Plan, blobSeen map[string]struct{}) {
	localID := parsed.manifest.LocalIDs[scene.file]
	identityKey := scene.file
	if localID != "" {
		identityKey = localID
	}
	sceneID := deterministicUUID(request.DeploymentKey + "\x00scene\x00" + identityKey)
	renditions := []storage.RenditionGraph{}
	for position, oldPath := range scene.data.Files {
		sourceID, relativePath, ok := remapSourcePath(oldPath, request.SourceRemap, request.PathRemap)
		if !ok {
			plan.Exclusions = append(plan.Exclusions, Action{Kind: "file", Source: oldPath, Target: sceneID,
				Reason: "no explicit source/path remap"})
			continue
		}
		plan.Remaps = append(plan.Remaps, Action{Kind: "file", Source: oldPath, Target: sourceID + ":" + relativePath,
			Reason: "explicit operator remap"})
		matches := locations[sourceID+"\x00"+relativePath]
		if len(matches) != 1 || !matches[0].Available {
			plan.Exclusions = append(plan.Exclusions, Action{Kind: "file", Source: oldPath, Target: sceneID,
				Reason: "target inventory has no unique available byte identity"})
			continue
		}
		if !matches[0].Verified || matches[0].BlobID == "" {
			plan.Exclusions = append(plan.Exclusions, Action{Kind: "file", Source: oldPath, Target: sceneID,
				Reason: pendingVerificationReason})
			continue
		}
		blob, err := service.catalog.GetPortableBlobReference(ctx, matches[0].BlobID)
		if err != nil {
			plan.Exclusions = append(plan.Exclusions, Action{Kind: "file", Source: oldPath, Target: sceneID,
				Reason: "target blob identity is unavailable"})
			continue
		}
		if _, exists := blobSeen[blob.ID]; !exists {
			snapshot.Blobs = append(snapshot.Blobs, blob)
			blobSeen[blob.ID] = struct{}{}
		}
		inspection := matches[0].Inspection
		container, video, audio := inspection.Container, inspection.VideoCodec, ""
		if len(inspection.Audio) > 0 {
			audio = inspection.Audio[0].Codec
		}
		if container == "" {
			container, video, audio = scene.data.File.Format, scene.data.File.VideoCodec, scene.data.File.AudioCodec
		}
		duration := inspection.DurationMS
		if duration == 0 {
			seconds, _ := strconv.ParseFloat(scene.data.File.Duration, 64)
			duration = int64(seconds * 1000)
		}
		renditionID := deterministicUUID(sceneID + "\x00rendition\x00" + blob.SHA256)
		renditions = append(renditions, storage.RenditionGraph{Rendition: storage.Rendition{
			ID: renditionID, BlobID: blob.ID, Position: int64(position), Label: path.Base(oldPath), Container: container,
			VideoCodec: video, AudioCodec: audio, Width: choosePositive(inspection.Width, scene.data.File.Width),
			Height: choosePositive(inspection.Height, scene.data.File.Height), Bitrate: scene.data.File.Bitrate,
			DurationMS: duration, CreatedAt: epochTime()}, Availability: storage.BlobAvailability{
			BlobID: blob.ID, SHA256: blob.SHA256, SizeBytes: blob.SizeBytes, AvailableLocations: []storage.AvailableLocation{}}})
	}
	if len(renditions) == 0 {
		plan.Exclusions = append(plan.Exclusions, Action{Kind: "scene", Source: scene.file, Target: sceneID,
			Reason: "scene has no remapped available file"})
		return
	}
	editionID := deterministicUUID(sceneID + "\x00edition\x00original")
	presentationID := deterministicUUID(editionID + "\x00presentation\x00source")
	for index := range renditions {
		renditions[index].Rendition.PresentationID = presentationID
	}
	aliases := []storage.ExternalAlias{}
	if localID != "" {
		aliases = append(aliases, storage.ExternalAlias{Namespace: legacyNamespace(request.DeploymentKey, "scene"),
			ExternalID: localID, SceneID: sceneID, CreatedAt: epochTime()})
	}
	for _, external := range scene.data.StashIDs {
		if external.StashID != "" {
			aliases = append(aliases, storage.ExternalAlias{Namespace: externalNamespace(external.Endpoint, "scene"),
				ExternalID: external.StashID, SceneID: sceneID, CreatedAt: epochTime()})
		}
	}
	snapshot.Scenes = append(snapshot.Scenes, storage.PortableCatalogScene{Scene: storage.Scene{ID: sceneID,
		LibraryID: request.LibraryID, Title: scene.data.Title, CreatedAt: epochTime(), UpdatedAt: epochTime()},
		Editions: []storage.EditionGraph{{Edition: storage.Edition{ID: editionID, SceneID: sceneID, Name: "Original",
			CreatedAt: epochTime()}, Presentations: []storage.PresentationGraph{{Presentation: storage.Presentation{
			ID: presentationID, EditionID: editionID, Kind: "source", Projection: "rectilinear", StereoLayout: "mono",
			EyeOrder: "not_applicable", FlatViewMode: "viewport", CreatedAt: epochTime()}, Renditions: renditions}}}},
		Aliases: aliases})
	plan.Creates = append(plan.Creates, Action{Kind: "scene", Source: scene.file, Target: sceneID,
		Reason: "create canonical scene graph from remapped byte identities"})
	associate := func(kind storage.CatalogEntityKind, names []string) {
		for position, name := range names {
			entityID := entityIDs[kind][strings.ToLower(strings.TrimSpace(name))]
			if entityID == "" {
				plan.Exclusions = append(plan.Exclusions, Action{Kind: "missing_reference", Source: name,
					Target: sceneID, Reason: "referenced entity is absent from the pinned export"})
				continue
			}
			snapshot.Relationships = append(snapshot.Relationships, storage.PortableCatalogRelationship{
				SceneID: sceneID, EntityID: entityID, Position: int64(position)})
			plan.Associations = append(plan.Associations, Action{Kind: string(kind), Source: name, Target: sceneID,
				Reason: "preserve exported scene relationship"})
		}
	}
	associate(storage.CatalogEntityPerformer, scene.data.Performers)
	if scene.data.Studio != "" {
		associate(storage.CatalogEntityStudio, []string{scene.data.Studio})
	}
	associate(storage.CatalogEntityTag, scene.data.Tags)
	for index, marker := range scene.data.Markers {
		startMS, startErr := secondsToMS(marker.Seconds)
		endMS, endErr := secondsToOptionalMS(marker.EndSeconds)
		if startErr != nil || endErr != nil {
			plan.Unsupported = append(plan.Unsupported, Action{Kind: "marker", Source: marker.Title,
				Target: sceneID, Reason: "invalid timestamp"})
			continue
		}
		markerID := deterministicUUID(sceneID + "\x00marker\x00" + strconv.Itoa(index))
		tags := []storage.CatalogEntity{}
		for _, tagName := range append([]string{marker.PrimaryTag}, marker.Tags...) {
			if tagID := entityIDs[storage.CatalogEntityTag][strings.ToLower(strings.TrimSpace(tagName))]; tagID != "" {
				tags = append(tags, storage.CatalogEntity{ID: tagID})
			}
		}
		snapshot.Markers = append(snapshot.Markers, storage.PortableCatalogMarker{Marker: storage.SceneMarker{
			ID: markerID, SceneID: sceneID, Title: marker.Title, StartMS: startMS, EndMS: endMS, Tags: tags,
			EditionTimings: []storage.SceneMarkerEditionTiming{{EditionID: editionID, StartMS: startMS, EndMS: endMS}},
			CreatedAt:      epochTime(), UpdatedAt: epochTime()}})
	}
	if scene.data.Cover != "" {
		plan.Exclusions = append(plan.Exclusions, Action{Kind: "embedded_cover", Source: scene.file, Target: sceneID,
			Reason: "embedded bytes are not treated as a generated-cache filename; artwork can be regenerated or selected after import"})
	}
	for field := range scene.data.CustomFields {
		plan.Unsupported = append(plan.Unsupported, Action{Kind: "custom_field", Source: field, Target: sceneID,
			Reason: "untyped custom value retained only in the immutable source export"})
	}
}

// untitledSceneName is what the preview shows for a scene without a title: its first file.
func untitledSceneName(record string, scene sceneJSON) string {
	if len(scene.Files) != 0 && len(scene.Files[0]) <= 4096 {
		return scene.Files[0]
	}
	return record
}

func pendingVerificationCount(plan Plan) int {
	count := 0
	for _, action := range plan.Exclusions {
		if action.Reason == pendingVerificationReason {
			count++
		}
	}
	return count
}

func remapSourcePath(oldPath string, sources, paths map[string]string) (string, string, bool) {
	normalized := strings.ReplaceAll(strings.TrimSpace(oldPath), "\\", "/")
	bestPrefix, bestOriginal := "", ""
	for prefix := range sources {
		candidate := strings.TrimSuffix(strings.ReplaceAll(strings.TrimSpace(prefix), "\\", "/"), "/")
		if candidate != "" && (normalized == candidate || strings.HasPrefix(normalized, candidate+"/")) && len(candidate) > len(bestPrefix) {
			bestPrefix, bestOriginal = candidate, prefix
		}
	}
	if bestPrefix == "" || strings.TrimSpace(sources[bestOriginal]) == "" {
		return "", "", false
	}
	targetPrefix := strings.Trim(strings.ReplaceAll(paths[bestOriginal], "\\", "/"), "/")
	suffix := strings.TrimPrefix(normalized, bestPrefix)
	relative := path.Clean(strings.Trim(strings.TrimSuffix(targetPrefix, "/")+"/"+strings.TrimPrefix(suffix, "/"), "/"))
	if relative == "." || relative == ".." || strings.HasPrefix(relative, "../") {
		return "", "", false
	}
	return strings.TrimSpace(sources[bestOriginal]), relative, true
}

func deterministicUUID(value string) string {
	digest := sha256.Sum256([]byte(value))
	digest[6] = (digest[6] & 0x0f) | 0x50
	digest[8] = (digest[8] & 0x3f) | 0x80
	hexValue := hex.EncodeToString(digest[:16])
	return hexValue[:8] + "-" + hexValue[8:12] + "-" + hexValue[12:16] + "-" + hexValue[16:20] + "-" + hexValue[20:]
}

func legacyNamespace(deploymentKey, kind string) string {
	return "stash:" + strings.ToLower(strings.TrimSpace(deploymentKey)) + ":" + kind
}

func externalNamespace(endpoint, kind string) string {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	host := strings.ToLower(parsed.Hostname())
	if err != nil || host == "" {
		digest := sha256.Sum256([]byte(endpoint))
		host = "endpoint-" + hex.EncodeToString(digest[:8])
	}
	return "stash-box:" + host + ":" + kind
}

func epochTime() time.Time { return time.Unix(0, 0).UTC() }

func secondsToMS(value string) (int64, error) {
	seconds, err := strconv.ParseFloat(strings.TrimSpace(value), 64)
	if err != nil || seconds < 0 {
		return 0, ErrInvalidExport
	}
	return int64(seconds * 1000), nil
}

func secondsToOptionalMS(value string) (*int64, error) {
	if strings.TrimSpace(value) == "" {
		return nil, nil
	}
	result, err := secondsToMS(value)
	return &result, err
}

func choosePositive(primary, fallback int64) int64 {
	if primary > 0 {
		return primary
	}
	return fallback
}

func sortPlan(plan *Plan) {
	less := func(values []Action) {
		sort.Slice(values, func(i, j int) bool {
			left, right := values[i], values[j]
			return left.Kind+"\x00"+left.Source+"\x00"+left.Target < right.Kind+"\x00"+right.Source+"\x00"+right.Target
		})
	}
	less(plan.Creates)
	less(plan.Associations)
	less(plan.Remaps)
	less(plan.Ambiguities)
	less(plan.Exclusions)
	less(plan.Unsupported)
}
