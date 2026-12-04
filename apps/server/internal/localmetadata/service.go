// Package localmetadata owns bounded, read-only sidecar discovery. The optional
// WASI plugin sees only XML; Core keeps paths, provenance, authority and files.
package localmetadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"image"
	_ "image/gif"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const PluginID = "app.velvetproject.metadata.local-nfo"
const Contract = "local-metadata.v1"

var (
	ErrUnavailable = errors.New("local NFO plugin unavailable")
	ErrNotFound    = errors.New("local NFO not found")
	ErrInvalid     = errors.New("invalid local metadata")
	ErrChanged     = errors.New("local metadata changed since preview")
)

type Plugins interface {
	List(context.Context) ([]extensions.Installation, error)
	InvokeCapability(context.Context, string, string, string, extensions.Invocation) (extensions.Response, error)
}
type Request struct {
	LocationID     string `json:"locationId,omitempty"`
	Apply          bool   `json:"apply,omitempty"`
	ExpectedDigest string `json:"expectedDigest,omitempty"`
}
type Claim struct {
	Field string          `json:"field"`
	Value json.RawMessage `json:"value"`
}
type Result struct {
	PluginVersion   string  `json:"pluginVersion"`
	LocationID      string  `json:"locationId"`
	NFOFile         string  `json:"nfoFile"`
	Digest          string  `json:"digest"`
	Claims          []Claim `json:"claims"`
	PosterAvailable bool    `json:"posterAvailable"`
	Applied         bool    `json:"applied"`
	PosterQueued    bool    `json:"posterQueued"`
	Warning         string  `json:"warning,omitempty"`
}
type Service struct {
	database    *storage.Database
	plugins     Plugins
	jobs        *jobs.Service
	artworkRoot string
	mu          sync.Mutex
}

func New(database *storage.Database, plugins Plugins, jobs *jobs.Service, artworkRoot string) *Service {
	return &Service{database: database, plugins: plugins, jobs: jobs, artworkRoot: artworkRoot}
}
func (s *Service) Import(ctx context.Context, libraryID, sceneID, actor string, request Request) (Result, error) {
	if s == nil || s.plugins == nil {
		return Result{}, ErrUnavailable
	}
	if len(request.LocationID) > 64 || len(request.ExpectedDigest) > 64 || (request.Apply && request.ExpectedDigest == "") {
		return Result{}, ErrInvalid
	}
	items, err := s.plugins.List(ctx)
	if err != nil {
		return Result{}, ErrUnavailable
	}
	version := ""
	for _, item := range items {
		if item.Manifest.ID == PluginID && item.State == extensions.StateEnabled {
			for _, contract := range item.Manifest.ResourceContracts["local-metadata"] {
				if contract == Contract {
					version = item.Manifest.Version
				}
			}
		}
	}
	if version == "" {
		return Result{}, ErrUnavailable
	}
	graph, err := s.database.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil || graph.Library.ID != libraryID {
		return Result{}, ErrNotFound
	}
	files, err := s.database.ListSceneFileLocations(ctx, sceneID)
	if err != nil {
		return Result{}, err
	}
	var selected storage.SceneFileLocation
	var resolvedRoot string
	unresolved := false
	for _, file := range files {
		if !file.Available || (request.LocationID != "" && file.LocationID != request.LocationID) {
			continue
		}
		candidate, loadErr := s.database.GetLibrarySource(ctx, file.SourceID)
		if loadErr == nil && candidate.LibraryID == libraryID && candidate.Enabled && !candidate.SystemManaged && candidate.Kind == storage.LibrarySourceKindFilesystem {
			// Through the source resolver: an unresolved source is never read.
			if sourceroot.Check(candidate.Locator) != nil {
				unresolved = true
				continue
			}
			candidateRoot, resolveErr := sourceroot.Resolve(candidate.Locator)
			if resolveErr != nil {
				continue
			}
			selected, resolvedRoot = file, candidateRoot
			break
		}
	}
	if selected.LocationID == "" {
		if unresolved {
			return Result{}, ErrSourceUnresolved
		}
		return Result{}, ErrNotFound
	}
	root, err := os.OpenRoot(resolvedRoot)
	if err != nil {
		return Result{}, ErrNotFound
	}
	defer root.Close()
	dir := filepath.Dir(selected.RelativePath)
	stem := strings.TrimSuffix(filepath.Base(selected.RelativePath), filepath.Ext(selected.RelativePath))
	var xmlData []byte
	var nfoName string
	for _, name := range []string{stem + ".nfo", "movie.nfo"} {
		xmlData, err = readBounded(root, filepath.Join(dir, name), 512<<10)
		if err == nil {
			nfoName = name
			break
		}
		if !errors.Is(err, os.ErrNotExist) {
			return Result{}, ErrInvalid
		}
	}
	if len(xmlData) == 0 {
		return Result{}, ErrNotFound
	}
	payload, _ := json.Marshal(map[string]any{"contract": Contract, "operation": "parse", "xml": string(xmlData)})
	response, err := s.plugins.InvokeCapability(ctx, PluginID, "resource", "local-metadata", extensions.Invocation{Method: "POST", Payload: payload})
	if err != nil {
		return Result{}, ErrUnavailable
	}
	if !response.OK || len(response.Payload) > 65536 {
		return Result{}, ErrInvalid
	}
	var parsed struct {
		Contract string  `json:"contract"`
		Claims   []Claim `json:"claims"`
		Poster   string  `json:"poster"`
	}
	if json.Unmarshal(response.Payload, &parsed) != nil || parsed.Contract != Contract || len(parsed.Claims) == 0 || len(parsed.Claims) > 6 {
		return Result{}, ErrInvalid
	}
	fields := map[string]bool{"title": true, "description": true, "release_date": true, "studio": true, "performers": true, "tags": true}
	seen := map[string]bool{}
	for _, claim := range parsed.Claims {
		if !fields[claim.Field] || seen[claim.Field] || !json.Valid(claim.Value) || len(claim.Value) > 40000 {
			return Result{}, ErrInvalid
		}
		seen[claim.Field] = true
	}
	names := []string{}
	if safePoster(parsed.Poster) {
		names = append(names, parsed.Poster)
	}
	names = append(names, stem+"-poster.jpg", "poster.jpg", "poster.png", "folder.jpg")
	var poster []byte
	var posterName string
	for _, name := range names {
		if !safePoster(name) {
			continue
		}
		data, readErr := readBounded(root, filepath.Join(dir, name), 12<<20)
		if errors.Is(readErr, os.ErrNotExist) {
			continue
		}
		if readErr != nil {
			return Result{}, ErrInvalid
		}
		if !validPoster(data) {
			return Result{}, ErrInvalid
		}
		poster, posterName = data, name
		break
	}
	digest := sha256.New()
	for _, part := range [][]byte{[]byte(selected.LocationID), []byte(version), xmlData, []byte(posterName), poster} {
		_, _ = digest.Write(part)
		_, _ = digest.Write([]byte{0})
	}
	result := Result{PluginVersion: version, LocationID: selected.LocationID, NFOFile: nfoName, Digest: hex.EncodeToString(digest.Sum(nil)), Claims: parsed.Claims, PosterAvailable: len(poster) > 0}
	if !request.Apply {
		return result, nil
	}
	if request.ExpectedDigest != result.Digest {
		return Result{}, ErrChanged
	}
	// Serialize provider creation inside this service; storage owns claim idempotency.
	s.mu.Lock()
	defer s.mu.Unlock()
	providers, err := s.database.ListMetadataProviders(ctx, libraryID)
	if err != nil {
		return Result{}, err
	}
	var provider storage.MetadataProvider
	for _, candidate := range providers {
		if candidate.Key == "local-nfo" {
			provider = candidate
			break
		}
	}
	if provider.ID == "" {
		provider, err = s.database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{LibraryID: libraryID, Key: "local-nfo", Name: "Local NFO", Version: version, AllowedFields: []string{"title", "description", "release_date", "studio", "performers", "tags"}})
		if err != nil {
			return Result{}, err
		}
	}
	evidence, _ := json.Marshal(map[string]any{"plugin": map[string]string{"id": PluginID, "version": version, "contract": Contract}, "inputDigest": result.Digest})
	values := make([]storage.ProviderMetadataClaim, 0, len(parsed.Claims))
	now := time.Now().UTC()
	for _, claim := range parsed.Claims {
		values = append(values, storage.ProviderMetadataClaim{Field: claim.Field, ValueJSON: claim.Value, EvidenceJSON: evidence, Confidence: 1, Authority: 50, ObservedAt: now})
	}
	if err = s.database.AccumulateSceneMetadataClaims(ctx, provider.ID, sceneID, values); err != nil {
		return Result{}, err
	}
	result.Applied = true
	if len(poster) > 0 {
		if err = s.importPoster(ctx, libraryID, sceneID, posterName, poster); err != nil {
			result.Warning = "poster_import_failed"
		} else {
			result.PosterQueued = true
		}
	}
	return result, nil
}
func readBounded(root *os.Root, name string, limit int64) ([]byte, error) {
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() || info.Size() > limit {
		return nil, ErrInvalid
	}
	data, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil || int64(len(data)) > limit {
		return nil, ErrInvalid
	}
	return data, nil
}
func safePoster(name string) bool {
	if name == "" || len(name) > 255 || strings.ContainsAny(name, "/\\:\x00") || name != filepath.Base(name) {
		return false
	}
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png", ".gif":
		return true
	}
	return false
}
func validPoster(data []byte) bool {
	config, format, err := image.DecodeConfig(bytes.NewReader(data))
	return err == nil && config.Width > 0 && config.Height > 0 && config.Width <= 10000 && config.Height <= 10000 && (format == "jpeg" || format == "png" || format == "gif")
}
func (s *Service) importPoster(ctx context.Context, libraryID, sceneID, name string, data []byte) error {
	if s.jobs == nil || s.artworkRoot == "" {
		return ErrUnavailable
	}
	hash := sha256.Sum256(data)
	digest := hex.EncodeToString(hash[:])
	sourceRoot := filepath.Join(s.artworkRoot, "local-nfo")
	relative := filepath.Join(libraryID, digest+strings.ToLower(filepath.Ext(name)))
	target := filepath.Join(sourceRoot, relative)
	if err := os.MkdirAll(filepath.Dir(target), 0700); err != nil {
		return err
	}
	file, err := os.OpenFile(target, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0600)
	if err == nil {
		_, err = file.Write(data)
		closeErr := file.Close()
		if err == nil {
			err = closeErr
		}
		if err != nil {
			_ = os.Remove(target)
			return err
		}
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	blob, err := s.database.ImportManualArtwork(ctx, libraryID, sourceRoot, filepath.ToSlash(relative), digest, int64(len(data)), time.Now().UTC())
	if err != nil {
		return err
	}
	_, _, _, _, err = s.jobs.StartUploadedArtwork(ctx, libraryID, jobs.StartUploadedArtworkParams{TargetKind: storage.ArtworkTargetScene, TargetID: sceneID, Role: "cover", BlobID: blob, Actor: "provider:local-nfo", IdempotencyKey: "local-nfo/" + sceneID + "/" + digest, Width: 1280, Height: 720, Automatic: true})
	return err
}

// ErrSourceUnresolved reports a scene whose only files are on a source with
// no absolute locator: nothing is read.
var ErrSourceUnresolved = sourceroot.ErrSourceUnresolved
