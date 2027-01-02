package metadata

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	stdimage "image"
	_ "image/jpeg"
	_ "image/png"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/filenameparser"
	"github.com/Velvet-Project/velvet-server/internal/netguard"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

var (
	ErrOutboundDisabled       = errors.New("metadata provider outbound access is disabled")
	ErrProviderFailed         = errors.New("metadata provider failed")
	ErrResultTooLarge         = errors.New("metadata provider result is too large")
	ErrInvalidResult          = errors.New("metadata provider returned an invalid result")
	ErrUnsupportedDefinition  = errors.New("metadata provider definition is unsupported")
	ErrAmbiguousMatch         = errors.New("metadata provider match requires review")
	ErrContentIneligible      = errors.New("metadata provider is not eligible for this content")
	ErrMatchCandidateNotFound = errors.New("metadata match candidate not found")
	errImageDownloadFailed    = errors.New("provider image download failed")
)

type Repository interface {
	GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error)
	GetCatalogEntityWithAliases(context.Context, string) (storage.CatalogEntity, []storage.CatalogEntityAlias, error)
	GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
	AccumulateMetadataClaims(context.Context, string, string, []storage.ProviderMetadataClaim) ([]storage.MetadataClaim, error)
	AccumulateSceneMetadataClaims(context.Context, string, string, []storage.ProviderMetadataClaim) error
	RecordMetadataProviderEvent(context.Context, storage.MetadataProviderEvent) error
	ImportProviderGallery(context.Context, storage.ProviderGalleryImport) (storage.CatalogGallery, error)
	GetMetadataProviderSyncCursor(context.Context, string, string, string) (string, error)
	UpsertMetadataMatchCandidates(context.Context, string, string, string, []storage.MetadataMatchCandidateInput, time.Time) ([]storage.MetadataMatchCandidate, error)
	GetMetadataMatchDecision(context.Context, string, string, string) (string, error)
	ListSceneMediaFingerprints(context.Context, string, int) ([]storage.MediaFingerprint, error)
	ListSceneMetadataMatchPaths(context.Context, string, int) ([]string, error)
	ListSceneCatalogEntities(context.Context, string, storage.CatalogEntityKind) ([]storage.CatalogEntity, error)
}

type providerArtworkRepository interface {
	RequestThumbnail(context.Context, string, string, string, storage.ThumbnailParameters) (storage.GeneratedAsset, storage.Job, bool, error)
	BindAutomaticArtwork(context.Context, storage.ArtworkRecipe, string, string) (storage.CatalogArtwork, error)
}

// providerArtworkRegenerator makes an agent's artwork again from its pulled
// image (storage.Database).
type providerArtworkRegenerator interface {
	RegenerateThumbnail(context.Context, string, string, string, bool) (storage.GeneratedAsset, storage.Job, bool, error)
}

type SecretResolver interface {
	Resolve(context.Context, string) (string, error)
}

type ProviderSecretResolver interface {
	ResolveForProvider(context.Context, string, string) (string, error)
}

type Config struct {
	AssetStore          *assetstore.Store
	HTTPClient          *http.Client
	Secrets             SecretResolver
	ImageRoot           string
	RuntimeRoot         string
	MaxImageBytes       int64
	ImageImportsEnabled bool
	ResponseCache       ResponseCache
	CacheTTL            time.Duration
	// Plugins backs providers whose adapter is plugin. Without it those
	// providers fail with plugin_unavailable.
	Plugins PluginProviders
}

type Service struct {
	// scenePullDone, when set, is told each scene whose image pull completed
	// or was removed: it may release the scene's
	// frame-cover gate.
	scenePullDone          atomic.Pointer[func(string)]
	managedAssets          *assetstore.Store
	holds                  ProviderHolds
	repository             Repository
	review                 *MatchReview
	client                 *http.Client
	secrets                SecretResolver
	imageRoot, runtimeRoot string
	maxImageBytes          int64
	imageImportsEnabled    bool
	cache                  ResponseCache
	cacheTTL               time.Duration
	guardedClient          bool
	plugins                PluginProviders
	imagePulls             imagePuller
	hostSlotsMu            sync.Mutex
	hostSlots              map[string]chan struct{}
}

type metadataRunIDContextKey struct{}
type manualGalleryPullContextKey struct{}
type manualGalleryPullState struct{ visited map[string]bool }

// RunDiagnostic deliberately excludes raw provider/storage errors and customer data.
type RunDiagnostic struct {
	Code      string `json:"code"`
	Retryable bool   `json:"retryable"`
}

type RunResult struct {
	ProviderID          string    `json:"providerId"`
	EntityID            string    `json:"entityId"`
	Outcome             string    `json:"outcome"`
	ClaimCount          int       `json:"claimCount"`
	Attempts            int       `json:"attempts"`
	CompletedAt         time.Time `json:"completedAt"`
	ImportedImageCount  int       `json:"importedImageCount"`
	GalleryImportFailed bool      `json:"galleryImportFailed,omitempty"`
	// ImagePullQueued reports that the image list was queued for download
	// instead of downloaded during the refresh.
	ImagePullQueued bool           `json:"imagePullQueued,omitempty"`
	Diagnostic      *RunDiagnostic `json:"diagnostic,omitempty"`
}

type RunFailure struct {
	Code    string
	Cause   error
	RetryAt time.Time
}

func RetryAt(err error) time.Time {
	var failure *RunFailure
	if errors.As(err, &failure) {
		return failure.RetryAt
	}
	return time.Time{}
}

func (failure *RunFailure) Error() string {
	if failure == nil || failure.Cause == nil {
		return "metadata provider run failed"
	}
	return failure.Cause.Error()
}

func (failure *RunFailure) Unwrap() error {
	if failure == nil {
		return nil
	}
	return failure.Cause
}

func FailureCode(err error) (string, bool) {
	var failure *RunFailure
	if !errors.As(err, &failure) || strings.TrimSpace(failure.Code) == "" {
		return "", false
	}
	return failure.Code, true
}

type MatchCandidateImage struct {
	ContentType string
	Data        []byte
}

// fetchCandidateImage downloads an available candidate's first image through
// the provider's binding: a plugin provider resolves the URL through its
// plugin, and every download stays on the provider's approved image hosts.
func (service *Service) fetchCandidateImage(ctx context.Context, provider storage.MetadataProvider,
	candidate storage.MetadataMatchCandidate) (MatchCandidateImage, error) {
	var evidence struct {
		Images []candidateImage `json:"images"`
	}
	if err := json.Unmarshal(candidate.EvidenceJSON, &evidence); err != nil {
		return MatchCandidateImage{}, ErrInvalidResult
	}
	if provider.Adapter == storage.MetadataProviderAdapterPlugin {
		// A plugin-backed provider resolves image URLs through its plugin;
		// Core downloads only from image hosts an administrator approved.
		imageURL, lookupErr := service.pluginCandidateImageURL(ctx, provider, candidate)
		if lookupErr != nil {
			return MatchCandidateImage{}, lookupErr
		}
		evidence.Images = []candidateImage{{URL: imageURL}}
	} else if len(evidence.Images) == 0 || strings.TrimSpace(evidence.Images[0].URL) == "" {
		return MatchCandidateImage{}, ErrInvalidResult
	}
	parsed, err := url.Parse(evidence.Images[0].URL)
	if err != nil || parsed.Scheme != "https" || parsed.Host == "" || parsed.User != nil || !providerImageHostAllowed(provider, parsed.Hostname()) {
		return MatchCandidateImage{}, ErrOutboundDisabled
	}
	imageHostAllowed := func(host string) bool { return providerImageHostAllowed(provider, host) }
	request, err := http.NewRequestWithContext(withImageHosts(ctx, imageHostAllowed), http.MethodGet, parsed.String(), nil)
	if err != nil {
		return MatchCandidateImage{}, ErrProviderFailed
	}
	setProviderImageHeaders(request, provider.IsWebsitePlugin())
	response, err := service.client.Do(request)
	if errors.Is(err, ErrOutboundDisabled) {
		return MatchCandidateImage{}, fmt.Errorf("%w: provider image redirect host is not approved", ErrOutboundDisabled)
	}
	if err != nil {
		return MatchCandidateImage{}, errors.Join(ErrProviderFailed, err)
	}
	defer response.Body.Close()
	if response.Request == nil || response.Request.URL == nil || !providerImageHostAllowed(provider, response.Request.URL.Hostname()) ||
		response.StatusCode != http.StatusOK {
		return MatchCandidateImage{}, ErrProviderFailed
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	if !supportedRasterImageType(contentType) && contentType != "image/svg+xml" {
		return MatchCandidateImage{}, ErrInvalidResult
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, service.maxImageBytes+1))
	if err != nil || len(data) == 0 || int64(len(data)) > service.maxImageBytes {
		return MatchCandidateImage{}, ErrInvalidResult
	}
	if contentType == "image/svg+xml" {
		data, _, _, err = rasterizeProviderSVG(data)
		if err != nil {
			return MatchCandidateImage{}, err
		}
		contentType = "image/png"
	}
	return MatchCandidateImage{ContentType: contentType, Data: data}, nil
}

func supportedRasterImageType(contentType string) bool {
	switch strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])) {
	case "image/jpeg", "image/png", "image/webp", "image/avif":
		return true
	default:
		return false
	}
}

// providerImageHosts are the image hosts Core may download from for the
// provider. A plugin-backed provider gets only the image hosts an
// administrator approved, so revoking an approval stops downloads; a built-in
// provider has no approval model and keeps its configured hosts.
func providerImageHosts(provider storage.MetadataProvider) []string {
	if provider.Adapter == storage.MetadataProviderAdapterPlugin {
		_, approved := provider.ApprovedProviderHosts()
		return approved
	}
	return provider.ImageHosts
}

func providerImageHostAllowed(provider storage.MetadataProvider, hostname string) bool {
	for _, host := range providerImageHosts(provider) {
		if strings.EqualFold(hostname, host) {
			return true
		}
	}
	return false
}

// providerImageURLAllowed reports whether Core may download raw as one of
// the provider's images: an https URL without userinfo on an allowed host.
func providerImageURLAllowed(provider storage.MetadataProvider, raw string) bool {
	parsed, err := url.Parse(strings.TrimSpace(raw))
	return err == nil && parsed.Scheme == "https" && parsed.Host != "" && parsed.User == nil &&
		providerImageHostAllowed(provider, parsed.Hostname())
}

type imageHostsContextKey struct{}

// withImageHosts binds the hosts an image download may reach. Core's client
// refuses a redirect to any other host before it connects.
func withImageHosts(ctx context.Context, allowed func(string) bool) context.Context {
	return context.WithValue(ctx, imageHostsContextKey{}, allowed)
}

type providerRequest struct {
	Entity            providerEntity          `json:"entity"`
	AllowedFields     []string                `json:"allowedFields"`
	Drafts            *bool                   `json:"drafts,omitempty"`
	Fingerprints      *bool                   `json:"fingerprints,omitempty"`
	Cursor            string                  `json:"cursor,omitempty"`
	MediaFingerprints [][]providerFingerprint `json:"mediaFingerprints,omitempty"`
}

type providerFingerprint struct {
	Hash      string `json:"hash"`
	Algorithm string `json:"algorithm"`
}

type providerEntity struct {
	ID            string                  `json:"id"`
	Kind          string                  `json:"kind"`
	Name          string                  `json:"name"`
	ProviderID    string                  `json:"-"`
	DurationMS    int64                   `json:"-"`
	Cursor        string                  `json:"-"`
	Fingerprints  [][]providerFingerprint `json:"-"`
	TitleHints    []string                `json:"-"`
	StudioHints   []string                `json:"-"`
	StashIDs      []string                `json:"-"`
	HoldForReview bool                    `json:"-"`
}

var genericMediaFolders = map[string]struct{}{
	"adult": {}, "downloads": {}, "hd": {}, "library": {}, "media": {}, "movies": {}, "new": {},
	"scenes": {}, "uhd": {}, "videos": {}, "vr": {}, "4k": {}, "8k": {},
}

// Only explicit movie-folder markers count. Never send a path to TMDB or
// choose between disagreeing editions. The filename can contain unrelated IDs.
var tmdbFolderMarker = regexp.MustCompile(`(?i)(?:\{tmdb[-_:]([1-9][0-9]*)\}|\[tmdb[-_:]([1-9][0-9]*)\])`)

func tmdbFolderID(paths []string) string {
	var id string
	for _, path := range paths {
		end := strings.LastIndexAny(path, "/\\")
		if end < 0 {
			continue
		}
		for _, marker := range tmdbFolderMarker.FindAllStringSubmatch(path[:end], -1) {
			candidate := marker[1] + marker[2]
			if _, err := strconv.ParseInt(candidate, 10, 64); err != nil || (id != "" && id != candidate) {
				return ""
			}
			id = candidate
		}
	}
	return id
}

var stashDBPathMarker = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])\{?stashdb[-_:]([0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})\}?`)
var slrFolderDate = regexp.MustCompile(`(?i)\s*[-–—]\s*\d{4}-\d{2}-\d{2}\s*$`)
var slrLeadingIndex = regexp.MustCompile(`^\d+\s+`)
var slrQualityToken = regexp.MustCompile(`(?i)^\d+(?:p|k)$`)
var slrProjectionToken = regexp.MustCompile(`(?i)^(?:mkx|fisheye)\d+$`)
var slrYearFolder = regexp.MustCompile(`^\d{4}$`)

// DeriveScenePathStashDBIDs finds explicit StashDB UUID markers in source-relative
// scene folders and filenames. A path marker is evidence for a lookup, not a match.
func DeriveScenePathStashDBIDs(paths []string) []string {
	ids := make([]string, 0)
	seen := make(map[string]struct{})
	for _, relativePath := range paths {
		for _, match := range stashDBPathMarker.FindAllStringSubmatch(relativePath, -1) {
			id := strings.ToLower(match[1])
			if _, exists := seen[id]; exists {
				continue
			}
			seen[id] = struct{}{}
			ids = append(ids, id)
			if len(ids) == 16 {
				return ids
			}
		}
	}
	return ids
}

func sceneMatchHints(paths []string, durationMS int64) ([]string, []string) {
	titles, studios := make([]string, 0, len(paths)), make([]string, 0, len(paths))
	seenTitles, seenStudios := make(map[string]struct{}), make(map[string]struct{})
	add := func(target *[]string, seen map[string]struct{}, value string) {
		value = strings.TrimSpace(value)
		key := strings.ToLower(value)
		if value == "" {
			return
		}
		if _, exists := seen[key]; exists {
			return
		}
		seen[key] = struct{}{}
		*target = append(*target, value)
	}
	for _, relativePath := range paths {
		if title, studio, ok := sexLikeRealMatchHints(relativePath); ok {
			add(&titles, seenTitles, title)
			add(&studios, seenStudios, studio)
			continue
		}
		parsed := filenameparser.Parse(filenameparser.Input{RelativePath: relativePath, DurationMS: durationMS})
		add(&titles, seenTitles, parsed.Title)
		parts := strings.Split(filepath.ToSlash(filepath.Dir(relativePath)), "/")
		for _, part := range parts {
			candidate := strings.TrimSpace(part)
			if candidate == "" || candidate == "." {
				continue
			}
			if _, generic := genericMediaFolders[strings.ToLower(candidate)]; generic {
				continue
			}
			add(&studios, seenStudios, strings.TrimSpace(stashDBPathMarker.ReplaceAllString(candidate, "")))
			break
		}
		add(&studios, seenStudios, parsed.Studio)
	}
	return titles, studios
}

func sexLikeRealMatchHints(relativePath string) (string, string, bool) {
	parts := strings.Split(filepath.ToSlash(relativePath), "/")
	network := -1
	for index, part := range parts {
		if strings.EqualFold(strings.TrimSpace(part), "SexLikeReal (Network)") {
			network = index
			break
		}
	}
	if network < 0 || network >= len(parts)-1 {
		return "", "", false
	}
	studio := ""
	for _, part := range parts[network+1 : len(parts)-1] {
		candidate := strings.TrimSpace(stashDBPathMarker.ReplaceAllString(part, ""))
		if candidate == "" || candidate == "." || slrYearFolder.MatchString(candidate) || slrFolderDate.MatchString(candidate) {
			continue
		}
		studio = strings.TrimSpace(slrFolderDate.ReplaceAllString(candidate, ""))
		break
	}
	title := sexLikeRealFilenameTitle(parts[len(parts)-1], studio)
	if title == "" {
		title = sexLikeRealFolderTitle(parts)
	}
	if title == "" && studio == "" {
		return "", "", false
	}
	return title, studio, true
}

func sexLikeRealFolderTitle(parts []string) string {
	if len(parts) < 2 {
		return ""
	}
	folder := strings.TrimSpace(stashDBPathMarker.ReplaceAllString(parts[len(parts)-2], ""))
	folder = strings.TrimSpace(slrFolderDate.ReplaceAllString(folder, ""))
	if folder == "" || slrYearFolder.MatchString(folder) || strings.EqualFold(folder, "SexLikeReal (Network)") {
		return ""
	}
	return folder
}

func sexLikeRealFilenameTitle(fileName, studio string) string {
	stem := strings.TrimSuffix(fileName, filepath.Ext(fileName))
	stem = strings.TrimSpace(slrLeadingIndex.ReplaceAllString(stem, ""))
	if !strings.HasPrefix(strings.ToUpper(stem), "SLR_") {
		return ""
	}
	fields := trimSexLikeRealTail(strings.Split(stem[len("SLR_"):], "_"))
	fields = consumeSexLikeRealStudio(fields, studio)
	if len(fields) == 0 {
		return ""
	}
	if len(fields) == 1 || strings.Contains(fields[len(fields)-1], " ") {
		return strings.TrimSpace(fields[len(fields)-1])
	}
	return strings.TrimSpace(strings.Join(fields, " "))
}

func trimSexLikeRealTail(fields []string) []string {
	for len(fields) > 0 && (slrProjectionToken.MatchString(fields[len(fields)-1]) || slrProjectionWord(fields[len(fields)-1])) {
		fields = fields[:len(fields)-1]
	}
	if len(fields) > 0 && slrSceneID(fields[len(fields)-1]) {
		fields = fields[:len(fields)-1]
	}
	for len(fields) > 0 && (slrQualityToken.MatchString(fields[len(fields)-1]) || strings.EqualFold(fields[len(fields)-1], "original")) {
		fields = fields[:len(fields)-1]
	}
	return fields
}

func consumeSexLikeRealStudio(fields []string, studio string) []string {
	if strings.TrimSpace(studio) == "" {
		return fields
	}
	joined := ""
	for index, field := range fields {
		if index > 0 {
			joined += " "
		}
		joined += field
		if slrNamesEqual(joined, studio) {
			return fields[index+1:]
		}
	}
	return fields
}

func slrNamesEqual(left, right string) bool {
	compact := func(value string) string {
		value = strings.ToLower(strings.TrimSpace(value))
		return strings.NewReplacer(" ", "", "_", "", "-", "").Replace(value)
	}
	return compact(left) != "" && compact(left) == compact(right)
}

func slrProjectionWord(token string) bool {
	switch strings.ToLower(token) {
	case "lr", "tb", "mono", "180", "360", "190", "3dh":
		return true
	default:
		return false
	}
}

func slrSceneID(token string) bool {
	if len(token) < 4 {
		return false
	}
	for _, char := range token {
		if char < '0' || char > '9' {
			return false
		}
	}
	return true
}

// DeriveSceneMatchHints parses redacted title and folder-studio hints from source-relative paths.
// It intentionally returns no source paths. It is not the whole request: a run prefers linked
// studios and uses the scene's duration, and MatchEvidence shows exactly what a run sends.
func DeriveSceneMatchHints(paths []string, durationMS int64) ([]string, []string) {
	return sceneMatchHints(paths, durationMS)
}

// providerFingerprintPageSize bounds the fingerprint groups a built-in
// adapter request carries.
const providerFingerprintPageSize = 40

// groupProviderFingerprints builds one group per blob from its current
// fingerprints. A blob sends exactly one pHash: the most preferred supported
// recipe it has, so it falls back to an older recipe until the backfill reaches
// it and never sends two recipes at once.
func groupProviderFingerprints(values []storage.MediaFingerprint) [][]providerFingerprint {
	sentPHash := make(map[string]int)
	for _, item := range values {
		if item.Algorithm != storage.FingerprintStashVideoPHash {
			continue
		}
		if rank, supported := storage.PHashVersionPreference(item.AlgorithmVersion); supported {
			if best, found := sentPHash[item.BlobID]; !found || rank < best {
				sentPHash[item.BlobID] = rank
			}
		}
	}
	groups := make([][]providerFingerprint, 0, 40)
	indices := make(map[string]int)
	for _, item := range values {
		algorithm := ""
		value := item.Value
		switch item.Algorithm {
		case storage.FingerprintOSHash:
			if item.AlgorithmVersion != storage.FingerprintOSHashVersion {
				continue
			}
			algorithm = "OSHASH"
		case storage.FingerprintMD5:
			if item.AlgorithmVersion != storage.FingerprintMD5Version {
				continue
			}
			algorithm = "MD5"
		case storage.FingerprintStashVideoPHash:
			rank, supported := storage.PHashVersionPreference(item.AlgorithmVersion)
			if !supported || rank != sentPHash[item.BlobID] {
				continue
			}
			parsed, err := strconv.ParseUint(value, 16, 64)
			if err != nil {
				continue
			}
			value = strconv.FormatUint(parsed, 16)
			algorithm = "PHASH"
		default:
			continue
		}
		index, found := indices[item.BlobID]
		if !found {
			index = len(groups)
			indices[item.BlobID] = index
			groups = append(groups, nil)
		}
		if len(groups[index]) < 8 {
			groups[index] = append(groups[index], providerFingerprint{Hash: value, Algorithm: algorithm})
		}
	}
	return groups
}

type providerResponse struct {
	Compatibility *compatibilityDescriptor `json:"compatibility,omitempty"`
	Claims        []providerClaim          `json:"claims"`
}

type providerClaim struct {
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	Evidence   json.RawMessage `json:"evidence"`
	Confidence float64         `json:"confidence"`
	Authority  int64           `json:"authority"`
	ObservedAt time.Time       `json:"observedAt"`
}

func (service *Service) resolveProviderSecret(ctx context.Context, provider storage.MetadataProvider) (string, error) {
	if resolver, ok := service.secrets.(ProviderSecretResolver); ok {
		return resolver.ResolveForProvider(ctx, provider.SecretReference, provider.Endpoint)
	}
	return service.secrets.Resolve(ctx, provider.SecretReference)
}

func New(repository Repository, configuration Config) *Service {
	client := configuration.HTTPClient
	guardedClient := client == nil
	if guardedClient {
		client = &http.Client{Transport: netguard.NewTransport()}
	}
	boundedClient := *client
	boundedClient.Timeout = 0
	boundedClient.CheckRedirect = func(request *http.Request, via []*http.Request) error {
		if len(via) >= 3 || request.URL == nil || request.URL.Scheme != "https" || request.URL.User != nil || request.URL.Hostname() == "" {
			return ErrProviderFailed
		}
		if address, err := netip.ParseAddr(request.URL.Hostname()); err == nil && !netguard.IsPublicAddr(address) {
			return ErrProviderFailed
		}
		if allowed, bound := request.Context().Value(imageHostsContextKey{}).(func(string) bool); bound && !allowed(request.URL.Hostname()) {
			return ErrOutboundDisabled
		}
		return nil
	}
	maxImageBytes := configuration.MaxImageBytes
	if maxImageBytes == 0 {
		maxImageBytes = 16 << 20
	}
	cacheTTL := configuration.CacheTTL
	if cacheTTL <= 0 {
		cacheTTL = 6 * time.Hour
	}
	// Storage keeps Provider Holds durably; a repository that cannot keeps
	// them for the life of the process.
	holds, durable := repository.(ProviderHolds)
	if !durable {
		holds = &memoryHolds{holds: map[string]time.Time{}}
	}
	return &Service{repository: repository, review: &MatchReview{runs: repository}, client: &boundedClient, secrets: configuration.Secrets, holds: holds, managedAssets: configuration.AssetStore,
		imageRoot: strings.TrimSpace(configuration.ImageRoot), runtimeRoot: strings.TrimSpace(configuration.RuntimeRoot),
		maxImageBytes: maxImageBytes, imageImportsEnabled: configuration.ImageImportsEnabled,
		cache: configuration.ResponseCache, cacheTTL: cacheTTL, guardedClient: guardedClient, plugins: configuration.Plugins}
}

type RunOptions struct {
	SearchQuery   string
	ExternalID    string
	PullGalleries bool
	// Background marks a bulk run; it cannot carry a search or external id.
	Background bool
}

func normalizeRunOptions(options RunOptions) (RunOptions, error) {
	request, err := ValidateRunRequest(RunRequest{SearchQuery: options.SearchQuery, ExternalID: options.ExternalID,
		PullGalleries: options.PullGalleries, Background: options.Background})
	if err != nil {
		return RunOptions{}, fmt.Errorf("%w: %w", storage.ErrMetadataProviderInvalid, err)
	}
	options.SearchQuery, options.ExternalID = request.SearchQuery, request.ExternalID
	return options, nil
}

func (service *Service) Run(ctx context.Context, providerID, entityID, actor string) (RunResult, error) {
	return service.RunWithOptions(ctx, providerID, entityID, actor, RunOptions{})
}

func (service *Service) RunWithOptions(ctx context.Context, providerID, entityID, actor string,
	options RunOptions) (RunResult, error) {
	options, err := normalizeRunOptions(options)
	if err != nil {
		return RunResult{}, err
	}
	return service.run(ctx, providerID, entityID, actor, options)
}

func (service *Service) RunWithID(ctx context.Context, providerID, entityID, actor, runID string) (RunResult, error) {
	return service.RunWithIDOptions(ctx, providerID, entityID, actor, runID, RunOptions{})
}

func (service *Service) RunWithIDOptions(ctx context.Context, providerID, entityID, actor, runID string,
	options RunOptions) (RunResult, error) {
	if strings.TrimSpace(runID) == "" {
		return RunResult{}, storage.ErrMetadataProviderInvalid
	}
	options, err := normalizeRunOptions(options)
	if err != nil {
		return RunResult{}, err
	}
	return service.run(context.WithValue(ctx, metadataRunIDContextKey{}, runID), providerID, entityID, actor, options)
}

func (service *Service) run(ctx context.Context, providerID, entityID, actor string,
	options RunOptions) (RunResult, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" || len(actor) > 191 {
		return RunResult{}, storage.ErrMetadataProviderInvalid
	}
	provider, err := service.repository.GetMetadataProvider(ctx, providerID)
	if err != nil {
		return RunResult{}, err
	}
	// Resolve the entity.
	target, err := service.resolveRunEntity(ctx, provider, entityID)
	if err != nil {
		return RunResult{}, err
	}
	entity := target.entity
	capabilities := provider.Capabilities()
	if provider.LibraryID != target.libraryID || !provider.Enabled || !sceneOnlyAdmits(capabilities, entity) {
		return RunResult{}, storage.ErrMetadataProviderInvalid
	}
	// Queued requests may predate a reclassification. Only the resolved
	// type is authoritative, including for explicit searches and ID lookups.
	if provider.RequiresFilm() && !provider.IsTMDBPerson(entity.Kind) && target.contentType != "film" {
		return RunResult{}, service.failRun(ctx, provider, entityID, actor, "unsupported_definition", ErrContentIneligible)
	}
	// Build the request.
	if len(target.tmdbPeople) > 1 {
		entity.ProviderID, err = service.reviewedTMDBPerson(ctx, provider.ID, entityID, target.tmdbPeople)
		if err != nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "match_decision_unavailable", err)
		}
		if entity.ProviderID == "" && options.ExternalID == "" && options.SearchQuery == "" {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "match_review_required", ErrAmbiguousMatch)
		}
	}
	if options.PullGalleries {
		if ctx, provider, err = service.galleryImportPull(ctx, provider, capabilities, target, &entity); err != nil {
			return RunResult{}, err
		}
	}
	// A search replaces the entity's name and identity; Match Review still
	// needs what the entity was before the search.
	linkedProviderID, ownName := entity.ProviderID, entity.Name
	if options.ExternalID != "" {
		entity.ProviderID = options.ExternalID
	} else if options.SearchQuery != "" {
		entity.ProviderID = ""
		entity.Name = options.SearchQuery
	} else if entity.ProviderID == "" && target.contentType == "film" &&
		(provider.PluginID == storage.MetadataTMDBPluginID || provider.Adapter == storage.MetadataProviderAdapterTMDB) {
		paths, err := service.repository.ListSceneMetadataMatchPaths(ctx, entity.ID, sceneMatchPathLimit)
		if err != nil {
			return RunResult{}, err
		}
		entity.ProviderID = tmdbFolderID(paths)
	}
	entity.HoldForReview = service.review.holdsSearch(options)
	if provider.IsTMDBPerson(entity.Kind) {
		// Name searches on unlinked performers are always proposals, including
		// those requested by the library refresh scheduler.
		if entity.ProviderID == "" {
			// A queued ID refresh may have lost its link since scheduling.
			// Never turn it (or an old viewing-interest job) into a name search.
			if SystemActor(actor) && actor != personSearchActor {
				return RunResult{}, nil
			}
			entity.HoldForReview = true
		} else if !storage.ValidTMDBPersonID(entity.ProviderID) {
			return RunResult{}, storage.ErrMetadataProviderInvalid
		}
	}
	if capabilities.SceneMatchHints && entity.Kind == "scene" && entity.ProviderID == "" {
		if err := addSceneMatchHints(ctx, service.repository, &entity, options.SearchQuery != "", target.contentType == "film"); err != nil {
			return RunResult{}, err
		}
	}
	requested := storage.MetadataProviderEvent{ID: metadataEventID(ctx, "requested"), ProviderID: provider.ID, LibraryID: provider.LibraryID,
		Action: storage.MetadataProviderRunRequested, Actor: actor, EntityID: entityID,
		DetailJSON: safeEventDetail(map[string]any{"includeDrafts": provider.IncludeDrafts,
			"includeFingerprints": provider.IncludeFingerprints, "searchOverride": options.SearchQuery != "",
			"externalIdOverride": options.ExternalID != "", "pullGalleries": options.PullGalleries}), OccurredAt: time.Now().UTC()}
	if !provider.OutboundEnabled {
		requested.Action = storage.MetadataProviderRunDenied
		requested.DetailJSON = safeEventDetail(map[string]any{"code": "outbound_disabled"})
		if auditErr := service.repository.RecordMetadataProviderEvent(ctx, requested); auditErr != nil {
			return RunResult{}, errors.Join(ErrOutboundDisabled, auditErr)
		}
		return RunResult{}, ErrOutboundDisabled
	}
	if service.guardedClient && !publicProviderEndpoint(provider.Endpoint) {
		return RunResult{}, storage.ErrMetadataProviderInvalid
	}
	if err := service.repository.RecordMetadataProviderEvent(ctx, requested); err != nil {
		return RunResult{}, err
	}
	runContext, cancel := context.WithTimeout(ctx, fetchTimeout(provider))
	defer cancel()
	secret := ""
	if provider.SecretReference != "" {
		if service.secrets == nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "secret_unavailable", storage.ErrMetadataProviderInvalid)
		}
		secret, err = service.resolveProviderSecret(runContext, provider)
		if err != nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "secret_unavailable", ErrProviderFailed)
		}
	}
	requestBody, err := service.buildRequest(ctx, runContext, provider, entity, entityID, actor)
	if err != nil {
		return RunResult{}, err
	}
	// Eligibility, then fetch.
	if err := service.checkInvocable(ctx, provider, capabilities, entityID, actor); err != nil {
		return RunResult{}, err
	}
	claims, attempts, err := service.fetch(ctx, runContext, provider, entityID, actor, requestBody, secret)
	if err != nil {
		return RunResult{}, err
	}
	if len(claims) == 0 {
		return RunResult{}, service.failRun(ctx, provider, entityID, actor, "provider_misconfigured", ErrInvalidResult)
	}
	// A linked Stash-box performer can have a raw image list without a
	// separate set. Resolve it before review so the same decisions apply.
	emptyPortraits := false
	if options.PullGalleries && provider.PluginID == storage.MetadataStashBoxPluginID {
		claims, emptyPortraits = portraitPullClaims(provider, requestBody.Entity, claims)
	}
	// The Match Review gate.
	review := reviewRun{provider: provider, entityID: entityID,
		entity: requestBody.Entity, search: options.SearchQuery != "",
		linkedProviderID: linkedProviderID, ownName: ownName}
	galleryMatchApproved, stop := service.review.admits(runContext, review, claims)
	if stop == nil && options.PullGalleries && provider.PluginID == storage.MetadataStashBoxPluginID {
		stop = service.review.checkPortraitIdentity(runContext, review, claims, target.aliases)
	}
	if stop != nil {
		return RunResult{}, service.failRun(ctx, provider, entityID, actor, stop.Code, stop.Cause)
	}
	// The website gallery walk: a website plugin's profile lists its
	// galleries; Core fetches the ones it has not imported, a few per run,
	// only when it will import them.
	walk := refWalk{}
	if capabilities.WebsiteGalleries && requestBody.Entity.Kind == string(storage.CatalogEntityPerformer) &&
		provider.AutoGalleryPull && service.imageImportsEnabled && galleryMatchApproved {
		var extra []storage.ProviderMetadataClaim
		extra, walk = service.followImageSetRefs(runContext, provider, requestBody, claims, secret)
		claims, attempts = append(claims, extra...), attempts+walk.requests
	}
	// Publish claims. The refs only steer the walk; no provider has them
	// stored.
	refClaims := claims
	claims = withoutField(claims, "image_set_refs")
	claims = withoutField(claims, "tmdb_people_artwork")
	if len(claims) > 0 && !options.PullGalleries {
		var accumulateErr error
		if requestBody.Entity.Kind == "scene" {
			if provider.RequiresFilm() {
				for i := range claims {
					if claims[i].Field == "external_alias" {
						claims[i].FilmLookupID = requestBody.Entity.ProviderID
					}
				}
			}
			accumulateErr = service.repository.AccumulateSceneMetadataClaims(runContext, provider.ID, entityID, claims)
			// A unique title search result can still be a remake. Show the owner
			// and let the operator decide whether the two files belong together.
			if provider.RequiresFilm() && errors.Is(accumulateErr, storage.ErrMetadataMatchOwned) {
				if id := externalAliasID(claims); id != "" && (id != requestBody.Entity.ProviderID || errors.Is(accumulateErr, storage.ErrFilmCutReview)) {
					candidate := namedMatchCandidateFromClaims(claims, id, requestBody.Entity.Name)
					stop := service.review.await(runContext, reviewRun{provider: provider, entityID: entityID, entity: requestBody.Entity}, []storage.MetadataMatchCandidateInput{candidate})
					return RunResult{}, service.failRun(ctx, provider, entityID, actor, stop.Code, stop.Cause)
				}
			}
		} else {
			_, accumulateErr = service.repository.AccumulateMetadataClaims(runContext, provider.ID, entityID, claims)
		}
		if accumulateErr != nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "claim_rejected", accumulateErr)
		}
		if requestBody.Entity.Kind == string(storage.CatalogEntityPerformer) {
			service.linkIdentityAliases(runContext, provider, entityID, claims)
		}
	}
	// Images and galleries.
	importedImageCount := 0
	galleryImportFailed, imagePullQueued := false, false
	var diagnostic *RunDiagnostic
	if provider.PluginID == storage.MetadataTMDBPluginID && target.contentType == "film" && provider.AutoGalleryPull && service.imageImportsEnabled && galleryMatchApproved && providerImageHostAllowed(provider, "image.tmdb.org") {
		queued, queueErr := service.queueTMDBCredits(ctx, provider, entityID, actor, refClaims)
		if queueErr != nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "image_pull_queue_failed", queueErr)
		}
		imagePullQueued = queued
	}
	if capabilities.GalleryImport &&
		provider.AutoGalleryPull && service.imageImportsEnabled && galleryMatchApproved && service.queuesImagePull(actor) {
		// A background refresh hands its image list to the image-pull queue
		// so the download never holds a refresh worker.
		queued, queueErr := service.queueEntityImagePull(runContext, provider, requestBody.Entity.Kind, entityID, claims, actor,
			walk.remaining && walk.retryAt.IsZero())
		if queueErr != nil {
			return RunResult{}, service.failRun(ctx, provider, entityID, actor, "image_pull_queue_failed", queueErr)
		}
		imagePullQueued = imagePullQueued || queued
	} else if capabilities.GalleryImport &&
		provider.AutoGalleryPull && service.imageImportsEnabled && galleryMatchApproved {
		// The provider request timeout covers metadata lookup, not the subsequent
		// download and catalog import of a potentially large image set.
		galleryContext, cancelGallery := context.WithTimeout(ctx, 5*time.Minute)
		count, importErr := service.importEntityGallery(galleryContext, provider, requestBody.Entity.Kind, entityID, claims, actor)
		cancelGallery()
		importedImageCount = count
		if !options.PullGalleries && walk.remaining && walk.retryAt.IsZero() && (importErr == nil || count > 0) {
			service.requeueInterest(ctx, provider, entityID, time.Now().UTC())
		}
		if importErr != nil {
			galleryImportFailed = true
			diagnostic = &RunDiagnostic{Code: galleryImportFailureReason(importErr), Retryable: false}
			_ = service.repository.RecordMetadataProviderEvent(ctx, storage.MetadataProviderEvent{
				ID: metadataEventID(ctx, "gallery-import-failed"), ProviderID: provider.ID,
				LibraryID: provider.LibraryID, Action: storage.MetadataProviderGalleryImportFailed,
				Actor: actor, EntityID: entityID,
				DetailJSON: safeEventDetail(map[string]any{"reason": galleryImportFailureReason(importErr)}),
				OccurredAt: time.Now().UTC(),
			})
		}
	}
	if options.PullGalleries && !galleryImportFailed {
		walkFailed := walk.failed
		if capabilities.WebsiteGalleries {
			pass := service.continueWebsiteGalleries(runContext, provider, requestBody, refClaims, entityID, actor, secret, walk)
			walk, walkFailed, galleryImportFailed = pass.walk, pass.walkFailed, pass.importFailed
			attempts += pass.requests
			importedImageCount += pass.imported
		}
		if walkFailed || walk.remaining || !walk.retryAt.IsZero() || (importedImageCount == 0 && !emptyPortraits) {
			galleryImportFailed = true
		}
		if galleryImportFailed {
			diagnostic = &RunDiagnostic{Code: "image_import_failed", Retryable: false}
		}
	}
	if !options.PullGalleries && !walk.retryAt.IsZero() {
		// A rate limit cut the walk short: resume it when the hold ends.
		service.requeueInterest(ctx, provider, entityID, walk.retryAt)
	}
	completed := time.Now().UTC()
	claimCount := len(claims)
	if options.PullGalleries {
		claimCount = 0
	}
	if err := service.recordTerminalEvent(ctx, storage.MetadataProviderEvent{ID: metadataEventID(ctx, "completed"), ProviderID: provider.ID,
		LibraryID: provider.LibraryID, Action: storage.MetadataProviderRunCompleted, Actor: actor, EntityID: entityID,
		DetailJSON: safeEventDetail(map[string]any{"claimCount": claimCount, "attempts": attempts,
			"importedImageCount": importedImageCount, "galleryImportFailed": galleryImportFailed,
			"imagePullQueued": imagePullQueued}), OccurredAt: completed}); err != nil {
		return RunResult{}, err
	}
	return RunResult{ProviderID: provider.ID, EntityID: entityID, Outcome: "matched", ClaimCount: claimCount, Attempts: attempts,
		ImportedImageCount: importedImageCount, GalleryImportFailed: galleryImportFailed, ImagePullQueued: imagePullQueued,
		Diagnostic: diagnostic, CompletedAt: completed}, nil
}

// fetchWithAdapter performs one built-in adapter lookup and returns
// permitted provider claims. Every returned error has already been recorded
// as a failed run.
func (service *Service) fetchWithAdapter(ctx, runContext context.Context, provider storage.MetadataProvider,
	entityID, actor string, requestBody providerRequest, secret string) ([]storage.ProviderMetadataClaim, int, error) {
	encoded, err := json.Marshal(requestBody)
	if err != nil {
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "request_invalid", ErrProviderFailed)
	}
	prepared, err := prepareAdapterRequest(provider, encoded, secret)
	if err != nil {
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "unsupported_definition", err)
	}
	var responseBody []byte
	attempts := 0
	maxAttempts := provider.MaxRetries + 1
	if provider.RequestBudget > 0 && maxAttempts > provider.RequestBudget {
		maxAttempts = provider.RequestBudget
	}
	for attempts < maxAttempts {
		if attempts > 0 {
			timer := time.NewTimer(time.Duration(100*(1<<min(attempts-1, 5))) * time.Millisecond)
			select {
			case <-runContext.Done():
				timer.Stop()
				err = runContext.Err()
			case <-timer.C:
			}
			if runContext.Err() != nil {
				break
			}
		}
		attempts++
		responseBody, err = service.request(runContext, provider, prepared)
		if err == nil || stopsImmediateProviderRetry(err) || errors.Is(err, ErrResultTooLarge) || errors.Is(err, ErrInvalidResult) || runContext.Err() != nil {
			break
		}
	}
	if err != nil {
		code := "provider_failed"
		if classified, ok := FailureCode(err); ok {
			code = classified
		}
		if errors.Is(err, ErrResultTooLarge) {
			code = "result_too_large"
		} else if errors.Is(runContext.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
		return nil, 0, service.failRun(ctx, provider, entityID, actor, code, err)
	}
	claims, err := decodeAdapterClaims(provider, requestBody.Entity, responseBody, time.Now().UTC())
	if err != nil {
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "invalid_result", err)
	}
	return claims, attempts, nil
}

func galleryImportFailureReason(err error) string {
	switch {
	case err == nil:
		return "none"
	case strings.Contains(err.Error(), "persist provider gallery"):
		return "gallery_persist_failed"
	case strings.Contains(err.Error(), "request provider artwork"):
		return "artwork_request_failed"
	case strings.Contains(err.Error(), "bind provider artwork"):
		return "artwork_bind_failed"
	case errors.Is(err, ErrOutboundDisabled):
		return "image_host_rejected"
	case errors.Is(err, ErrInvalidResult):
		return "image_integrity_failed"
	case errors.Is(err, errImageDownloadFailed):
		return "image_download_failed"
	default:
		return "image_import_failed"
	}
}

func externalAliasID(claims []storage.ProviderMetadataClaim) string {
	for _, providerClaim := range claims {
		if providerClaim.Field != "external_alias" {
			continue
		}
		var alias struct {
			ExternalID string `json:"externalId"`
		}
		if json.Unmarshal(providerClaim.ValueJSON, &alias) == nil {
			return strings.TrimSpace(alias.ExternalID)
		}
	}
	return ""
}

func namedMatchCandidateFromClaims(claims []storage.ProviderMetadataClaim, externalID, fallbackName string) storage.MetadataMatchCandidateInput {
	name := fallbackName
	var aliases []string
	var urls []candidateURL
	var images []candidateImage
	for _, claim := range claims {
		switch claim.Field {
		case "name":
			var remoteName string
			if json.Unmarshal(claim.ValueJSON, &remoteName) == nil && strings.TrimSpace(remoteName) != "" {
				name = remoteName
			}
		case "aliases":
			_ = json.Unmarshal(claim.ValueJSON, &aliases)
		case "urls":
			_ = json.Unmarshal(claim.ValueJSON, &urls)
		case "images":
			_ = json.Unmarshal(claim.ValueJSON, &images)
		}
	}
	if len(aliases) > 10 {
		aliases = aliases[:10]
	}
	if len(urls) > 10 {
		urls = urls[:10]
	}
	if len(images) > 5 {
		images = images[:5]
	}
	return storage.MetadataMatchCandidateInput{ExternalID: externalID, DisplayName: name,
		EvidenceJSON: mustJSON(map[string]any{"providerId": externalID, "aliases": aliases,
			"urls": urls, "images": images})}
}

func performerMatchCandidateFromClaims(claims []storage.ProviderMetadataClaim, externalID, fallbackName string,
	imageCount int) storage.MetadataMatchCandidateInput {
	name := fallbackName
	var aliases []string
	var urls []candidateURL
	var images []candidateImage
	disambiguation, gender, birthDate, country := "", "", "", ""
	for _, claim := range claims {
		switch claim.Field {
		case "name":
			var remoteName string
			if json.Unmarshal(claim.ValueJSON, &remoteName) == nil && strings.TrimSpace(remoteName) != "" {
				name = remoteName
			}
		case "aliases":
			_ = json.Unmarshal(claim.ValueJSON, &aliases)
		case "urls":
			_ = json.Unmarshal(claim.ValueJSON, &urls)
		case "images":
			_ = json.Unmarshal(claim.ValueJSON, &images)
		case "disambiguation":
			_ = json.Unmarshal(claim.ValueJSON, &disambiguation)
		case "gender":
			_ = json.Unmarshal(claim.ValueJSON, &gender)
		case "birth_date":
			_ = json.Unmarshal(claim.ValueJSON, &birthDate)
		case "country":
			_ = json.Unmarshal(claim.ValueJSON, &country)
		}
	}
	if len(aliases) > 6 {
		aliases = aliases[:6]
	}
	if len(urls) > 4 {
		urls = urls[:4]
	}
	if len(images) > 1 {
		images = images[:1]
	}
	return storage.MetadataMatchCandidateInput{ExternalID: externalID, DisplayName: name,
		EvidenceJSON: mustJSON(map[string]any{"providerId": externalID, "nameOnly": true,
			"imageCount": imageCount, "aliases": aliases, "urls": urls, "images": images,
			"disambiguation": disambiguation, "gender": gender, "birthDate": birthDate, "country": country})}
}

// entityImageSetsFromClaims returns the run's image sets: every distinct
// performer set for a website plugin, which returns its profile and each
// gallery as separate sets, and the first set otherwise.
func entityImageSetsFromClaims(provider storage.MetadataProvider,
	claims []storage.ProviderMetadataClaim) (storage.CatalogEntityKind, []providerEntityImageSet, bool) {
	kind, first, ok := entityImageSetFromClaims(claims)
	if !ok {
		return "", nil, false
	}
	if !provider.IsWebsitePlugin() {
		return kind, []providerEntityImageSet{first}, true
	}
	sets := []providerEntityImageSet{}
	seen := map[string]struct{}{}
	for _, item := range claims {
		var value providerEntityImageSet
		if item.Field != "performer_image_set" || json.Unmarshal(item.ValueJSON, &value) != nil ||
			value.externalID() == "" || value.GalleryExternalID == "" {
			continue
		}
		if _, duplicate := seen[value.GalleryExternalID]; duplicate {
			continue
		}
		seen[value.GalleryExternalID] = struct{}{}
		sets = append(sets, value)
	}
	return storage.CatalogEntityPerformer, sets, len(sets) > 0
}

func entityImageSetFromClaims(claims []storage.ProviderMetadataClaim) (storage.CatalogEntityKind, providerEntityImageSet, bool) {
	for _, providerClaim := range claims {
		kind := storage.CatalogEntityKind("")
		switch providerClaim.Field {
		case "performer_image_set":
			kind = storage.CatalogEntityPerformer
		case "studio_image_set":
			kind = storage.CatalogEntityStudio
		case "scene_image_set":
			kind = storage.CatalogEntityKind("scene")
		default:
			continue
		}
		var value providerEntityImageSet
		if json.Unmarshal(providerClaim.ValueJSON, &value) == nil && value.externalID() != "" {
			return kind, value, true
		}
	}
	// Existing Stash-box connections already permit the raw scene `images`
	// claim. Derive the import set so upgrading Velvet does not require an
	// administrator to reconnect every provider before scene covers work.
	value := providerEntityImageSet{}
	for _, providerClaim := range claims {
		switch providerClaim.Field {
		case "external_alias":
			var alias struct {
				ExternalID string `json:"externalId"`
			}
			if json.Unmarshal(providerClaim.ValueJSON, &alias) == nil {
				value.SceneExternalID = strings.TrimSpace(alias.ExternalID)
			}
		case "title":
			_ = json.Unmarshal(providerClaim.ValueJSON, &value.Title)
		case "images":
			var images []struct {
				ID     string `json:"id"`
				URL    string `json:"url"`
				Width  int64  `json:"width"`
				Height int64  `json:"height"`
			}
			if json.Unmarshal(providerClaim.ValueJSON, &images) == nil {
				for _, image := range images {
					if image.ID != "" && image.URL != "" {
						value.Images = append(value.Images, providerEntityImage{ExternalID: image.ID,
							URL: image.URL, Width: image.Width, Height: image.Height, Rights: "provider terms apply"})
					}
				}
			}
		}
	}
	if value.SceneExternalID != "" && strings.TrimSpace(value.Title) != "" && len(value.Images) > 0 {
		value.GalleryExternalID = value.SceneExternalID + ":images"
		return storage.CatalogEntityKind("scene"), value, true
	}
	return "", providerEntityImageSet{}, false
}

type providerEntityImageSet struct {
	FilmID               string                `json:"filmId,omitempty"`
	PerformerExternalID  string                `json:"performerExternalId"`
	PerformerExternalIDs []string              `json:"performerExternalIds"`
	StudioExternalID     string                `json:"studioExternalId"`
	GalleryExternalID    string                `json:"galleryExternalId"`
	SceneExternalID      string                `json:"sceneExternalId"`
	Title                string                `json:"title"`
	Images               []providerEntityImage `json:"images"`
}

func (value providerEntityImageSet) externalID() string {
	if value.StudioExternalID != "" {
		return value.StudioExternalID
	}
	if value.SceneExternalID != "" {
		return value.SceneExternalID
	}
	return value.PerformerExternalID
}

type providerEntityImage struct {
	Width       int64  `json:"width"`
	Height      int64  `json:"height"`
	ExternalID  string `json:"externalId"`
	URL         string `json:"url"`
	SHA256      string `json:"sha256"`
	Rights      string `json:"rights"`
	Attribution string `json:"attribution"`
	CapturedAt  string `json:"capturedAt"`
}

func (service *Service) importEntityGallery(ctx context.Context, provider storage.MetadataProvider, entityKind string,
	entityID string, claims []storage.ProviderMetadataClaim, actor string) (int, error) {
	imageKind, sets, found := entityImageSetsFromClaims(provider, claims)
	if !found {
		return 0, nil
	}
	// A failed set keeps what the other sets downloaded; the first error is
	// still reported.
	total := 0
	var firstErr error
	for _, value := range sets {
		if len(value.Images) == 0 {
			continue
		}
		imported, err := service.importEntityImageSet(ctx, provider, entityKind, entityID, imageKind, value, actor)
		total += imported
		if err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return total, firstErr
}

// importEntityImageSet downloads one provider image list and binds its images
// as the entity's artwork. A scene's list, and a performer's photo set, is
// also recorded as its provider gallery; a studio's is its logo
// and a stash-box performer's is the performer's portraits,
// never a gallery, so storage records their images alone.
func (service *Service) importEntityImageSet(ctx context.Context, provider storage.MetadataProvider, entityKind string,
	entityID string, imageKind storage.CatalogEntityKind, value providerEntityImageSet, actor string) (int, error) {
	if len(value.Images) == 0 {
		return 0, nil
	}
	if string(imageKind) != entityKind {
		return 0, ErrInvalidResult
	}
	if (service.imageRoot == "" && !service.managedAssets.UsesS3()) || service.runtimeRoot == "" || service.maxImageBytes < 1024 || service.maxImageBytes > 64<<20 {
		return 0, ErrProviderFailed
	}
	if provider.PluginID == storage.MetadataTMDBPluginID {
		if entityKind == "scene" {
			graph, err := service.repository.GetCanonicalSceneGraph(ctx, entityID)
			if err != nil {
				return 0, err
			}
			if graph.Scene.ContentType != "film" || graph.Scene.LibraryID != provider.LibraryID || sceneRunEntity(graph, provider.Key).ProviderID != value.SceneExternalID || value.SceneExternalID == "" {
				return 0, ErrContentIneligible
			}
		} else {
			resolver, ok := service.repository.(tmdbCreditResolver)
			if !ok || value.FilmID == "" {
				return 0, ErrContentIneligible
			}
			target, err := resolver.TMDBCreditTarget(ctx, provider.ID, value.FilmID, entityKind, value.externalID())
			if err != nil {
				return 0, err
			}
			if target == "" || target != entityID {
				return 0, ErrContentIneligible
			}
		}
	}
	files, createdPaths, skippedImageError, err := service.downloadProviderGalleryFiles(ctx, provider, entityID, value)
	committed := false
	defer func() {
		if !committed {
			for _, path := range createdPaths {
				_ = os.Remove(path)
			}
		}
	}()
	if err != nil {
		return 0, err
	}
	if len(files) == 0 {
		return 0, ErrInvalidResult
	}
	sourceRoot := filepath.Join(service.imageRoot, provider.ID)
	if service.managedAssets.UsesS3() {
		sourceRoot = service.managedAssets.ProviderRoot(provider.ID)
	}
	galleryResult, err := service.repository.ImportProviderGallery(ctx, storage.ProviderGalleryImport{ProviderID: provider.ID,
		FilmID: value.FilmID, ManualPull: ctx.Value(manualGalleryPullContextKey{}) != nil,
		EntityKind: entityKind, EntityID: entityID, EntityExternalID: value.externalID(),
		RelatedPerformerExternalIDs: value.PerformerExternalIDs,
		GalleryExternalID:           value.GalleryExternalID, SceneExternalID: value.SceneExternalID, Title: value.Title,
		SourceRoot: sourceRoot, Files: files, ObservedAt: time.Now().UTC(),
		RunID: metadataRunID(ctx)})
	if err != nil {
		return 0, fmt.Errorf("%w: persist provider gallery", ErrProviderFailed)
	}
	committed = true
	// The provider's own order of its images: its first is its primary.
	// An item is found by its bytes, so an image another set
	// shares (a different identity, the same digest) keeps this set's place;
	// one the import kept from an earlier set has none.
	listed := make(map[string]int64, len(value.Images))
	for index, image := range value.Images {
		if _, duplicate := listed[image.ExternalID]; !duplicate {
			listed[image.ExternalID] = int64(index)
		}
	}
	positions := make(map[string]int64, len(files))
	for _, file := range files {
		if index, known := listed[file.ExternalID]; known {
			if _, duplicate := positions[file.SHA256]; !duplicate {
				positions[file.SHA256] = index
			}
		}
	}
	// A studio image's role is decided from the size the provider declared
	// for it, before any download: a square one is the studio's
	// mark; a wide one, or one of unknown size, its logo. A set whose images
	// are all square keeps them as logos too, so such a studio does not lose
	// the logo it had.
	declaredSquare := map[string]bool{}
	setHasWideImage := false
	if imageKind == storage.CatalogEntityStudio {
		square := make(map[string]bool, len(value.Images))
		for _, image := range value.Images {
			isSquare := storage.IsSquareStudioImage(image.Width, image.Height)
			square[image.ExternalID] = isSquare
			if !isSquare {
				setHasWideImage = true
			}
		}
		for _, file := range files {
			if square[file.ExternalID] {
				declaredSquare[file.SHA256] = true
			}
		}
	}
	for _, item := range galleryResult.Items {
		if item.Image.BlobID == "" {
			continue
		}
		artworkRepository, ok := service.repository.(providerArtworkRepository)
		if !ok {
			continue
		}
		type studioRole struct {
			role, recipe, prefix string
			thumbnail            func(bool) storage.ThumbnailParameters
		}
		roles := []studioRole{{string(storage.ArtworkRoleLogo), storage.ProviderStudioLogoRecipeVersion,
			"provider-studio-logo-", storage.ProviderStudioLogoThumbnail}}
		if imageKind == storage.CatalogEntityStudio && declaredSquare[item.Image.BlobSHA256] {
			mark := studioRole{string(storage.ArtworkRoleMark), storage.ProviderStudioMarkRecipeVersion,
				"provider-studio-mark-", storage.ProviderStudioMarkThumbnail}
			roles = []studioRole{mark}
			if !setHasWideImage {
				roles = append(roles, studioRole{string(storage.ArtworkRoleLogo),
					storage.ProviderStudioLogoRecipeVersion, "provider-studio-logo-", storage.ProviderStudioLogoThumbnail})
			}
		}
		if imageKind != storage.CatalogEntityStudio {
			roles = roles[:1]
		}
		for _, studio := range roles {
			targetKind, role, recipeVersion, idempotencyPrefix := storage.ArtworkTargetPerformer,
				string(storage.ArtworkRolePortrait), "provider-portrait-v1", "provider-portrait-"
			if imageKind == storage.CatalogEntityStudio {
				targetKind, role, recipeVersion, idempotencyPrefix = storage.ArtworkTargetStudio,
					studio.role, studio.recipe, studio.prefix
			} else if string(imageKind) == "scene" {
				targetKind, role, recipeVersion, idempotencyPrefix = storage.ArtworkTargetScene,
					string(storage.ArtworkRoleCover), "provider-scene-cover-v1", "provider-scene-cover-"
			}
			width, height := int64(640), int64(640)
			if targetKind == storage.ArtworkTargetScene {
				width, height = 1280, 720
				if provider.PluginID == storage.MetadataTMDBPluginID && item.Image.Height > item.Image.Width {
					width, height = 800, 1200
				}
			}
			blobID := item.Image.BlobID
			requestDigest := sha256.Sum256([]byte(provider.ID + "\x00" + entityID + "\x00" + blobID))
			interactive := actor != "" && !strings.HasPrefix(actor, "system:")
			thumbnail := storage.ThumbnailParameters{Width: width, Height: height, RecipeVersion: recipeVersion,
				Interactive: interactive}
			if targetKind == storage.ArtworkTargetStudio {
				// A logo keeps its transparency and its own size;
				// a mark is padded to a square too.
				thumbnail = studio.thumbnail(interactive)
			}
			asset, _, _, artworkErr := artworkRepository.RequestThumbnail(ctx, provider.LibraryID,
				blobID, idempotencyPrefix+hex.EncodeToString(requestDigest[:]), thumbnail)
			if artworkErr != nil {
				return 0, fmt.Errorf("%w: request provider artwork", ErrProviderFailed)
			}
			// A re-pull makes failed artwork again from the image just pulled,
			// told apart by why it failed.
			if regenerator, ok := artworkRepository.(providerArtworkRegenerator); ok {
				if key := providerArtworkRepairKey(asset, idempotencyPrefix+hex.EncodeToString(requestDigest[:])); key != "" {
					if _, _, _, artworkErr = regenerator.RegenerateThumbnail(ctx, provider.LibraryID, asset.ID, key,
						false); artworkErr != nil {
						return 0, fmt.Errorf("%w: pull provider artwork again", ErrProviderFailed)
					}
				}
			}
			position := providerArtworkPosition(provider, positions, len(value.Images), item)
			if _, artworkErr = artworkRepository.BindAutomaticArtwork(ctx, storage.ArtworkRecipe{
				LibraryID: provider.LibraryID, TargetKind: targetKind, TargetID: entityID,
				Role: role, Version: recipeVersion, PriorityKey: provider.Key + "/" + item.Image.ID,
				SourcePosition: position,
			}, asset.ID, "system:metadata-provider"); artworkErr != nil {
				return 0, fmt.Errorf("%w: bind provider artwork", ErrProviderFailed)
			}
		}
	}
	// Once the set has a wide image, its square images are the studio's mark
	// only: a logo candidate an earlier, all-square pull made from them goes,
	// so it cannot outrank the wide logo. A person's choice of
	// logo is kept.
	if imageKind == storage.CatalogEntityStudio && setHasWideImage {
		if retirer, ok := service.repository.(studioLogoRetirer); ok {
			keys := []string{}
			for _, item := range galleryResult.Items {
				if item.Image.ID != "" && declaredSquare[item.Image.BlobSHA256] {
					keys = append(keys, provider.Key+"/"+item.Image.ID)
				}
			}
			if err := retirer.RetireStudioLogoCandidates(ctx, provider.LibraryID, entityID, keys); err != nil {
				return 0, fmt.Errorf("%w: retire square studio logos", ErrProviderFailed)
			}
		}
	}
	return len(files), skippedImageError
}

func providerArtworkPosition(provider storage.MetadataProvider, positions map[string]int64, listed int, item storage.GalleryItem) *int64 {
	if index, known := positions[item.Image.BlobSHA256]; known {
		return &index
	}
	// A nil position preserves a candidate's previous rank. Give archived
	// TMDB originals an explicit rank after every currently listed image,
	// including any whose download failed.
	if provider.PluginID == storage.MetadataTMDBPluginID {
		retained := int64(listed) + item.Position
		return &retained
	}
	return nil
}

// studioLogoRetirer removes a studio's automatic logo candidates for images
// that are its mark now.
type studioLogoRetirer interface {
	RetireStudioLogoCandidates(ctx context.Context, libraryID, studioID string, priorityKeys []string) error
}

func (service *Service) downloadProviderGalleryFiles(ctx context.Context, provider storage.MetadataProvider, entityID string,
	gallery providerEntityImageSet) ([]storage.ProviderGalleryFile, []string, error, error) {
	type downloadedProviderImage struct {
		file    storage.ProviderGalleryFile
		path    string
		created bool
		err     error
	}
	results := make([]downloadedProviderImage, len(gallery.Images))
	var wait sync.WaitGroup
	slots := make(chan struct{}, 4)
	var failure sync.Mutex
	var firstErr error
	for index, image := range gallery.Images {
		wait.Add(1)
		go func(index int, image providerEntityImage) {
			defer wait.Done()
			select {
			case slots <- struct{}{}:
				defer func() { <-slots }()
			case <-ctx.Done():
				results[index].err = ctx.Err()
				return
			}
			var file storage.ProviderGalleryFile
			var path string
			var created bool
			var err error
			for attempt := 0; attempt <= provider.MaxRetries; attempt++ {
				file, path, created, err = service.downloadProviderImage(ctx, provider, entityID, gallery, image)
				if err == nil || !errors.Is(err, ErrProviderFailed) || ctx.Err() != nil {
					break
				}
			}
			if err != nil && !errors.Is(err, ErrInvalidResult) {
				failure.Lock()
				if firstErr == nil {
					firstErr = err
				}
				failure.Unlock()
			}
			results[index] = downloadedProviderImage{file: file, path: path, created: created, err: err}
		}(index, image)
	}
	wait.Wait()
	files := make([]storage.ProviderGalleryFile, 0, len(results))
	createdPaths := make([]string, 0, len(results))
	var skipped error
	for _, result := range results {
		if result.created {
			createdPaths = append(createdPaths, result.path)
		}
		if result.err != nil {
			if errors.Is(result.err, ErrInvalidResult) {
				skipped = ErrInvalidResult
			}
			continue
		}
		if result.file.ExternalID == "" && result.file.RelativePath == "" {
			continue
		}
		files = append(files, result.file)
	}
	if ctx.Err() != nil {
		return nil, createdPaths, skipped, ctx.Err()
	}
	// One image that fails to download (a timeout, a 5xx) no longer discards
	// the others; it is reported as skipped. The gallery fails only when
	// nothing downloaded.
	if firstErr != nil {
		if len(files) == 0 {
			return nil, createdPaths, skipped, firstErr
		}
		skipped = firstErr
	}
	return files, createdPaths, skipped, nil
}

const (
	firefoxUserAgent   = "Mozilla/5.0 (Windows NT 10.0; Win64; x64; rv:153.0) Gecko/20100101 Firefox/153.0"
	firefoxImageAccept = "image/avif,image/webp,image/png,image/svg+xml,image/*;q=0.8,*/*;q=0.5"
)

func setProviderImageHeaders(request *http.Request, website bool) {
	if website {
		request.Header.Set("Accept", firefoxImageAccept)
		request.Header.Set("User-Agent", firefoxUserAgent)
		request.Header.Set("Accept-Language", "en-US,en;q=0.5")
		return
	}
	request.Header.Set("Accept", "image/jpeg,image/png,image/webp,image/avif,image/svg+xml")
}

func (service *Service) downloadProviderImage(ctx context.Context, provider storage.MetadataProvider, entityID string,
	gallery providerEntityImageSet,
	image providerEntityImage) (storage.ProviderGalleryFile, string, bool, error) {
	if image.Width < -1 || image.Height < -1 || image.Width > 65535 || image.Height > 65535 {
		return storage.ProviderGalleryFile{}, "", false, ErrInvalidResult
	}
	parsedURL, err := url.Parse(image.URL)
	if err != nil || parsedURL.Scheme != "https" || parsedURL.Host == "" || parsedURL.User != nil {
		return storage.ProviderGalleryFile{}, "", false, ErrInvalidResult
	}
	imageHostAllowed := func(host string) bool { return providerImageHostAllowed(provider, host) }
	if !imageHostAllowed(parsedURL.Hostname()) {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: provider image host is not approved", ErrOutboundDisabled)
	}
	request, err := http.NewRequestWithContext(withImageHosts(ctx, imageHostAllowed), http.MethodGet, image.URL, nil)
	if err != nil {
		return storage.ProviderGalleryFile{}, "", false, ErrProviderFailed
	}
	setProviderImageHeaders(request, provider.IsWebsitePlugin())
	hostSlots := defaultImagePullHosts
	if provider.IsWebsitePlugin() {
		hostSlots = websiteImagePullHosts
	}
	release, err := service.acquireImageHost(ctx, parsedURL.Hostname(), hostSlots)
	if err != nil {
		return storage.ProviderGalleryFile{}, "", false, err
	}
	defer release()
	response, err := service.client.Do(request)
	if errors.Is(err, ErrOutboundDisabled) {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: provider image redirect host is not approved", ErrOutboundDisabled)
	}
	if err != nil {
		return storage.ProviderGalleryFile{}, "", false, errors.Join(ErrProviderFailed, errImageDownloadFailed, err)
	}
	if response.Request == nil || response.Request.URL == nil || !imageHostAllowed(response.Request.URL.Hostname()) {
		response.Body.Close()
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: provider image host is not approved", ErrOutboundDisabled)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		if provider.IsWebsitePlugin() &&
			(response.StatusCode == http.StatusForbidden || response.StatusCode == http.StatusTooManyRequests) {
			return storage.ProviderGalleryFile{}, "", false, ErrInvalidResult
		}
		return storage.ProviderGalleryFile{}, "", false, errors.Join(ErrProviderFailed, errImageDownloadFailed)
	}
	contentType := strings.ToLower(strings.TrimSpace(strings.Split(response.Header.Get("Content-Type"), ";")[0]))
	if !supportedRasterImageType(contentType) && contentType != "image/svg+xml" {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: unsupported provider image type", ErrInvalidResult)
	}
	if contentType != "image/svg+xml" && (image.Width < 0 || image.Height < 0) {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: provider image dimensions are unknown", ErrInvalidResult)
	}
	if err := os.MkdirAll(service.runtimeRoot, 0o750); err != nil {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("stage provider image: %w", err)
	}
	staged, err := os.CreateTemp(service.runtimeRoot, "provider-image-*.partial")
	if err != nil {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("stage provider image: %w", err)
	}
	stagedPath := staged.Name()
	defer os.Remove(stagedPath)
	hasher := sha256.New()
	var written int64
	var copyErr error
	width, height := image.Width, image.Height
	if contentType == "image/svg+xml" {
		var source []byte
		source, copyErr = io.ReadAll(io.LimitReader(response.Body, min(service.maxImageBytes, maxProviderSVGBytes)+1))
		if copyErr == nil && len(source) > 0 && int64(len(source)) <= service.maxImageBytes && len(source) <= maxProviderSVGBytes {
			sourceDigest := sha256.Sum256(source)
			if image.SHA256 == "" || hex.EncodeToString(sourceDigest[:]) == image.SHA256 {
				var converted []byte
				var rasterWidth, rasterHeight int
				converted, rasterWidth, rasterHeight, copyErr = rasterizeProviderSVG(source)
				width, height = int64(rasterWidth), int64(rasterHeight)
				if copyErr == nil && int64(len(converted)) <= service.maxImageBytes {
					written, copyErr = io.Copy(io.MultiWriter(staged, hasher), bytes.NewReader(converted))
				}
			} else {
				copyErr = ErrInvalidResult
			}
		} else {
			copyErr = ErrInvalidResult
		}
	} else {
		written, copyErr = io.Copy(io.MultiWriter(staged, hasher), io.LimitReader(response.Body, service.maxImageBytes+1))
	}
	closeErr := staged.Close()
	digest := hex.EncodeToString(hasher.Sum(nil))
	if copyErr != nil || closeErr != nil || written < 1 || written > service.maxImageBytes ||
		(contentType != "image/svg+xml" && image.SHA256 != "" && digest != image.SHA256) {
		return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: provider image integrity", ErrInvalidResult)
	}
	// TMDB supplies paths without dimensions. Read just the image header
	// so poster and backdrop recipes can be selected before inspection.
	if provider.PluginID == storage.MetadataTMDBPluginID && (width == 0 || height == 0) {
		if f, err := os.Open(stagedPath); err == nil {
			cfg, _, err := stdimage.DecodeConfig(f)
			_ = f.Close()
			if err == nil && cfg.Width > 0 && cfg.Height > 0 && cfg.Width <= 65535 && cfg.Height <= 65535 {
				width, height = int64(cfg.Width), int64(cfg.Height)
			}
		}
	}
	extension := imageExtension(parsedURL.Path, contentType)
	if contentType == "image/svg+xml" {
		extension = ".png"
	}
	providerSegment, entitySegment := provider.ID, entityID
	gallerySegment := providerPathSegment(gallery.GalleryExternalID)
	relativePath := filepath.ToSlash(filepath.Join(entitySegment, gallerySegment, digest+extension))
	var capturedAt *time.Time
	if image.CapturedAt != "" {
		parsed, err := time.Parse(time.DateOnly, image.CapturedAt)
		if err != nil {
			return storage.ProviderGalleryFile{}, "", false, ErrInvalidResult
		}
		capturedAt = &parsed
	}
	file := storage.ProviderGalleryFile{ExternalID: image.ExternalID, RelativePath: relativePath, SHA256: digest,
		Size: written, Width: width, Height: height, Rights: image.Rights, Attribution: image.Attribution, CapturedAt: capturedAt}
	if service.managedAssets.UsesS3() {
		if err := service.managedAssets.PublishProvider(ctx, provider.ID, relativePath, stagedPath); err != nil {
			return storage.ProviderGalleryFile{}, "", false, fmt.Errorf("%w: managed artwork storage unavailable", ErrProviderFailed)
		}
		// Never remove a published remote object on an ambiguous SQL commit failure.
		return file, "", false, nil
	}
	destination := filepath.Join(service.imageRoot, providerSegment, filepath.FromSlash(relativePath))
	root, rootErr := filepath.Abs(service.imageRoot)
	finalPath, finalErr := filepath.Abs(destination)
	if rootErr != nil || finalErr != nil || finalPath == root || !strings.HasPrefix(finalPath, root+string(os.PathSeparator)) {
		return storage.ProviderGalleryFile{}, "", false, ErrInvalidResult
	}
	objectPath := filepath.Join(service.imageRoot, ".objects", digest[:2], digest)
	if _, err := publishProviderImage(stagedPath, objectPath); err != nil {
		return storage.ProviderGalleryFile{}, "", false, err
	}
	created, err := linkProviderImageObject(objectPath, destination)
	if err != nil {
		return storage.ProviderGalleryFile{}, "", false, err
	}
	return file, destination, created, nil
}

func linkProviderImageObject(objectPath, destination string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return false, fmt.Errorf("create provider gallery directory: %w", err)
	}
	if err := os.Link(objectPath, destination); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return false, fmt.Errorf("link provider gallery image: %w", err)
		}
		matches, verifyErr := filesMatch(objectPath, destination)
		if verifyErr != nil || !matches {
			return false, fmt.Errorf("verify provider gallery image link: %w", verifyErr)
		}
		return false, nil
	}
	directory, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return false, fmt.Errorf("open provider gallery directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return false, fmt.Errorf("sync provider gallery directory: %w", err)
	}
	return true, nil
}

func providerPathSegment(value string) string {
	digest := sha256.Sum256([]byte(strings.TrimSpace(value)))
	return hex.EncodeToString(digest[:16])
}

func publishProviderImage(stagedPath, destination string) (bool, error) {
	if err := os.MkdirAll(filepath.Dir(destination), 0o750); err != nil {
		return false, fmt.Errorf("create provider image directory: %w", err)
	}
	if info, err := os.Stat(destination); err == nil && info.Mode().IsRegular() {
		if matches, verifyErr := filesMatch(stagedPath, destination); verifyErr != nil {
			return false, fmt.Errorf("verify provider image destination: %w", verifyErr)
		} else if !matches {
			return false, fmt.Errorf("provider image destination failed content-address verification")
		}
		return false, nil
	} else if err != nil && !errors.Is(err, os.ErrNotExist) {
		return false, fmt.Errorf("inspect provider image destination: %w", err)
	}
	source, err := os.Open(stagedPath)
	if err != nil {
		return false, fmt.Errorf("open staged provider image: %w", err)
	}
	defer source.Close()
	partial, err := os.CreateTemp(filepath.Dir(destination), ".provider-image-*.partial")
	if err != nil {
		return false, fmt.Errorf("create provider image partial: %w", err)
	}
	partialPath := partial.Name()
	defer os.Remove(partialPath)
	if _, err := io.Copy(partial, source); err != nil {
		_ = partial.Close()
		return false, fmt.Errorf("copy provider image: %w", err)
	}
	if err := partial.Sync(); err != nil {
		_ = partial.Close()
		return false, fmt.Errorf("sync provider image: %w", err)
	}
	if err := partial.Close(); err != nil {
		return false, fmt.Errorf("close provider image: %w", err)
	}
	if err := os.Link(partialPath, destination); err != nil {
		if !errors.Is(err, os.ErrExist) {
			return false, fmt.Errorf("publish provider image: %w", err)
		}
		matches, verifyErr := filesMatch(stagedPath, destination)
		if verifyErr != nil {
			return false, fmt.Errorf("verify concurrent provider image destination: %w", verifyErr)
		}
		if !matches {
			return false, fmt.Errorf("concurrent provider image destination failed content-address verification")
		}
		return false, nil
	}
	directory, err := os.Open(filepath.Dir(destination))
	if err != nil {
		return false, fmt.Errorf("open provider image directory: %w", err)
	}
	defer directory.Close()
	if err := directory.Sync(); err != nil {
		return false, fmt.Errorf("sync provider image directory: %w", err)
	}
	return true, nil
}

func filesMatch(leftPath, rightPath string) (bool, error) {
	left, err := os.ReadFile(leftPath)
	if err != nil {
		return false, err
	}
	right, err := os.ReadFile(rightPath)
	if err != nil {
		return false, err
	}
	return bytes.Equal(left, right), nil
}

func imageExtension(pathValue, contentType string) string {
	extension := pathExtension(pathValue)
	if extension != ".img" {
		return extension
	}
	switch strings.ToLower(strings.TrimSpace(strings.Split(contentType, ";")[0])) {
	case "image/jpeg":
		return ".jpg"
	case "image/png":
		return ".png"
	case "image/webp":
		return ".webp"
	case "image/avif":
		return ".avif"
	case "image/svg+xml":
		return ".svg"
	default:
		return ".img"
	}
}

func publicProviderEndpoint(raw string) bool {
	endpoint, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil || endpoint.Hostname() == "" {
		return false
	}
	if address, err := netip.ParseAddr(endpoint.Hostname()); err == nil {
		return netguard.IsPublicAddr(address)
	}
	return true
}

func (service *Service) request(ctx context.Context, provider storage.MetadataProvider, outbound adapterRequest) ([]byte, error) {
	if key, ok := providerReadCacheKey(provider.ID, outbound); ok && service.cache != nil {
		if cached, hit, err := service.cache.Get(ctx, key); err == nil && hit {
			return cached, nil
		}
	}
	if until := service.heldUntil(ctx, provider, time.Now()); !until.IsZero() {
		return nil, &RunFailure{Code: "rate_limited", Cause: ErrProviderFailed, RetryAt: until}
	}
	request, err := http.NewRequestWithContext(ctx, outbound.method, outbound.url, bytes.NewReader(outbound.body))
	if err != nil {
		return nil, ErrProviderFailed
	}
	request.Header = outbound.headers.Clone()
	response, err := service.client.Do(request)
	if err != nil {
		return nil, errors.Join(ErrProviderFailed, err)
	}
	defer response.Body.Close()
	if response.StatusCode < 200 || response.StatusCode >= 300 {
		if response.StatusCode == http.StatusTooManyRequests {
			until, named := time.Now().Add(time.Minute), true
			value := strings.TrimSpace(response.Header.Get("Retry-After"))
			if seconds, err := strconv.ParseInt(value, 10, 64); err == nil && seconds >= 0 && seconds <= 86400*365 {
				until = time.Now().Add(time.Duration(seconds) * time.Second)
			} else if date, err := http.ParseTime(value); err == nil && date.After(time.Now()) {
				until = date
			} else {
				named = false
			}
			service.holdProvider(ctx, provider, until, holdReason(named))
		}
		code := "provider_failed"
		switch {
		case response.StatusCode == http.StatusUnauthorized:
			code = "authentication_failed"
		case response.StatusCode == http.StatusForbidden:
			code = "permission_denied"
		case response.StatusCode == http.StatusTooManyRequests:
			code = "rate_limited"
		case response.StatusCode == http.StatusRequestTimeout:
			code = "timeout"
		case response.StatusCode >= 400 && response.StatusCode < 500:
			code = "request_invalid"
		case response.StatusCode >= 500:
			code = "upstream_unavailable"
		}
		retryAt := service.providerHold(ctx, provider)
		return nil, &RunFailure{Code: code, Cause: fmt.Errorf("%w: upstream status %d", ErrProviderFailed, response.StatusCode), RetryAt: retryAt}
	}
	limited := io.LimitReader(response.Body, provider.MaxResultBytes+1)
	result, err := io.ReadAll(limited)
	if err != nil {
		return nil, errors.Join(ErrProviderFailed, err)
	}
	if int64(len(result)) > provider.MaxResultBytes {
		return nil, ErrResultTooLarge
	}
	if key, ok := providerReadCacheKey(provider.ID, outbound); ok && service.cache != nil && len(result) <= maxCachedProviderBytes {
		_ = service.cache.Put(ctx, key, append([]byte(nil), result...), service.cacheTTL)
	}
	return result, nil
}

func stopsImmediateProviderRetry(err error) bool {
	code, _ := FailureCode(err)
	// Throttling is deferred to a later scheduled run, never retried in a tight loop.
	return code == "authentication_failed" || code == "permission_denied" || code == "request_invalid" || code == "rate_limited"
}

func decodeClaims(provider storage.MetadataProvider, encoded []byte) ([]storage.ProviderMetadataClaim, error) {
	decoder := json.NewDecoder(bytes.NewReader(encoded))
	decoder.DisallowUnknownFields()
	var result providerResponse
	if err := decoder.Decode(&result); err != nil {
		return nil, ErrInvalidResult
	}
	if decoder.Decode(&struct{}{}) != io.EOF || len(result.Claims) > 500 {
		return nil, ErrInvalidResult
	}
	claims := make([]storage.ProviderMetadataClaim, len(result.Claims))
	for index, value := range result.Claims {
		claims[index] = storage.ProviderMetadataClaim{Field: value.Field, ValueJSON: value.Value,
			EvidenceJSON: value.Evidence, Confidence: value.Confidence, Authority: value.Authority,
			ObservedAt: value.ObservedAt}
	}
	return normalizeCompatibilityClaims(provider, result.Compatibility, claims)
}

func (service *Service) failRun(ctx context.Context, provider storage.MetadataProvider, entityID, actor, code string, cause error) error {
	retryAt := RetryAt(cause)
	if code == "provider_failed" {
		if classified, ok := FailureCode(cause); ok {
			code = classified
		}
	}
	auditErr := service.recordTerminalEvent(ctx, storage.MetadataProviderEvent{ID: metadataEventID(ctx, "failed"), ProviderID: provider.ID,
		LibraryID: provider.LibraryID, Action: storage.MetadataProviderRunFailed, Actor: actor, EntityID: entityID,
		DetailJSON: safeEventDetail(map[string]any{"code": code}), OccurredAt: time.Now().UTC()})
	if auditErr != nil {
		cause = errors.Join(cause, auditErr)
	}
	return &RunFailure{Code: code, Cause: cause, RetryAt: retryAt}
}

func metadataRunID(ctx context.Context) string {
	value, _ := ctx.Value(metadataRunIDContextKey{}).(string)
	return value
}

func metadataEventID(ctx context.Context, phase string) string {
	runID := metadataRunID(ctx)
	if runID == "" {
		return ""
	}
	digest := sha256.Sum256([]byte(runID + "\x00" + phase))
	digest[6] = (digest[6] & 0x0f) | 0x50
	digest[8] = (digest[8] & 0x3f) | 0x80
	return fmt.Sprintf("%08x-%04x-%04x-%04x-%012x", digest[0:4], digest[4:6], digest[6:8], digest[8:10], digest[10:16])
}

func (service *Service) recordTerminalEvent(ctx context.Context, event storage.MetadataProviderEvent) error {
	auditContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	return service.repository.RecordMetadataProviderEvent(auditContext, event)
}

func safeEventDetail(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		return json.RawMessage(`{}`)
	}
	return encoded
}

// providerArtworkRepairKey is the key a re-pull regenerates a failed agent
// artwork asset under, or "" to leave it. Lost content
// (content_missing) is made again under a key of that loss. A generation
// failure is repaired only below the automatic attempt limit, and never for
// content that cannot be decoded, under a key of its attempt, so refreshes of
// the same failing image add no jobs. New content is a new asset (its
// identity is the image's), so its attempts start again.
func providerArtworkRepairKey(asset storage.GeneratedAsset, base string) string {
	if asset.Status != string(storage.GeneratedAssetFailed) {
		return ""
	}
	switch asset.Error.Code {
	case "content_missing":
		return fmt.Sprintf("%s-restore-%d", base, asset.UpdatedAt.UnixNano())
	case "media_damaged", "media_undecodable", "invalid_parameters":
		return ""
	}
	if asset.AttemptCount >= storage.AutomaticPresentationAssetAttemptLimit {
		return ""
	}
	return fmt.Sprintf("%s-repair-%d", base, asset.AttemptCount)
}
