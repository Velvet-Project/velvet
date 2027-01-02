package stashimport

import (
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
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	stashPageSize          = 500
	stashPageConcurrency   = 4
	maxConnectedRecords    = 500_000
	maxConnectedMediaRoots = 100
	maxGraphQLResponseSize = 16 << 20
	// Live plans retain decoded pages and re-encoded entries at once. This is
	// half the expanded archive limit to leave room for those copies and four
	// in-flight 16 MiB responses.
	maxConnectedImportRetainedBytes = 128 << 20
	connectionTestTimeout           = 30 * time.Second
	connectionTimeout               = 2 * time.Minute
)

var (
	ErrStashConnection     = errors.New("Stash connection failed")
	ErrStashAuthentication = errors.New("Stash authentication failed")
	ErrStashUnavailable    = errors.New("Stash is unavailable")
	ErrStashSchema         = errors.New("Stash API is incompatible")
	ErrStashPreviewChanged = errors.New("Stash changed after preview")
	ErrStashImportTooLarge = errors.New("connected Stash import exceeds its operation byte budget")
)

type ConnectionRequest struct {
	Endpoint string `json:"endpoint"`
	APIKey   string `json:"apiKey"`
}

type ConnectionResult struct {
	Version    string   `json:"version"`
	MediaRoots []string `json:"mediaRoots"`
}

type ConnectionPlanRequest struct {
	LibraryID     string            `json:"libraryId"`
	DeploymentKey string            `json:"deploymentKey"`
	Endpoint      string            `json:"endpoint"`
	APIKey        string            `json:"apiKey"`
	SourceRemap   map[string]string `json:"sourceRemap"`
	PathRemap     map[string]string `json:"pathRemap"`
}

type ConnectionApplyRequest struct {
	ConnectionPlanRequest
	ExpectedDigest string `json:"expectedDigest"`
}

type ConnectionPreview struct {
	SourceVersion       string                   `json:"sourceVersion"`
	Digest              string                   `json:"digest"`
	Creates             int                      `json:"creates"`
	Associations        int                      `json:"associations"`
	Remaps              int                      `json:"remaps"`
	Ambiguities         int                      `json:"ambiguities"`
	Exclusions          int                      `json:"exclusions"`
	Unsupported         int                      `json:"unsupported"`
	PendingVerification int                      `json:"pendingVerification"`
	ExclusionGroups     []ConnectionPreviewGroup `json:"exclusionGroups"`
}

type ConnectionPreviewGroup struct {
	Kind     string   `json:"kind"`
	Reason   string   `json:"reason"`
	Count    int      `json:"count"`
	Examples []string `json:"examples"`
}

type stashGraphQLClient struct {
	endpoint string
	apiKey   string
	client   *http.Client
	budget   *connectedImportBudget
}

type connectedImportBudget struct{ used atomic.Int64 }

func (budget *connectedImportBudget) charge(size int) error {
	if size < 0 || int64(size) > maxConnectedImportRetainedBytes {
		return ErrStashImportTooLarge
	}
	for {
		used := budget.used.Load()
		if used > maxConnectedImportRetainedBytes-int64(size) {
			return ErrStashImportTooLarge
		}
		if budget.used.CompareAndSwap(used, used+int64(size)) {
			return nil
		}
	}
}

type graphQLError struct {
	Message string `json:"message"`
}

type graphQLResponse struct {
	Data   json.RawMessage `json:"data"`
	Errors []graphQLError  `json:"errors"`
}

type stashConnectionPayload struct {
	Version struct {
		Version string `json:"version"`
	} `json:"version"`
	Configuration struct {
		General struct {
			Stashes []struct {
				Path string `json:"path"`
			} `json:"stashes"`
		} `json:"general"`
	} `json:"configuration"`
}

func (service *Service) TestConnection(ctx context.Context, request ConnectionRequest) (ConnectionResult, error) {
	ctx, cancel := context.WithTimeout(ctx, connectionTestTimeout)
	defer cancel()
	client, err := service.connectionClient(request.Endpoint, request.APIKey)
	if err != nil {
		return ConnectionResult{}, err
	}
	var payload stashConnectionPayload
	err = client.query(ctx, "VelvetStashConnection", `query VelvetStashConnection {
  version { version }
  configuration { general { stashes { path } } }
}`, nil, &payload)
	if err != nil {
		return ConnectionResult{}, err
	}
	version := normalizeStashVersion(payload.Version.Version)
	if err := requireSupportedVersion(version); err != nil {
		return ConnectionResult{}, err
	}
	roots := make([]string, 0, len(payload.Configuration.General.Stashes))
	seen := map[string]struct{}{}
	for _, stash := range payload.Configuration.General.Stashes {
		root := strings.TrimSpace(stash.Path)
		if root == "" || len(root) > 4096 {
			continue
		}
		if _, exists := seen[root]; !exists {
			if len(roots) == maxConnectedMediaRoots {
				return ConnectionResult{}, fmt.Errorf("%w: too many media roots", ErrStashConnection)
			}
			seen[root] = struct{}{}
			roots = append(roots, root)
		}
	}
	sort.Strings(roots)
	return ConnectionResult{Version: version, MediaRoots: roots}, nil
}

func (service *Service) PlanConnection(ctx context.Context, request ConnectionPlanRequest) (Plan, error) {
	ctx, cancel := context.WithTimeout(ctx, connectionTimeout)
	defer cancel()
	request.LibraryID, request.DeploymentKey = strings.TrimSpace(request.LibraryID), strings.TrimSpace(request.DeploymentKey)
	if request.LibraryID == "" || request.DeploymentKey == "" || len(request.DeploymentKey) > 80 || service.catalog == nil {
		return Plan{}, fmt.Errorf("%w: library, deployment key, and catalog are required", ErrInvalidExport)
	}
	client, err := service.connectionClient(request.Endpoint, request.APIKey)
	if err != nil {
		return Plan{}, err
	}
	connection, err := service.TestConnection(ctx, ConnectionRequest{Endpoint: request.Endpoint, APIKey: request.APIKey})
	if err != nil {
		return Plan{}, err
	}
	parsed, err := client.readCatalog(ctx, connection.Version)
	if err != nil {
		return Plan{}, err
	}
	canonical, err := json.Marshal(parsed.entries)
	if err != nil {
		return Plan{}, fmt.Errorf("encode connected Stash snapshot: %w", err)
	}
	sourceDigest := sha256.Sum256(canonical)
	plan, err := service.planParsed(ctx, Request{LibraryID: request.LibraryID, DeploymentKey: request.DeploymentKey,
		SourceRemap: request.SourceRemap, PathRemap: request.PathRemap}, parsed, hex.EncodeToString(sourceDigest[:]))
	if err != nil {
		return Plan{}, err
	}
	plan.Digest, err = connectionPlanDigest(request, client.endpoint, plan)
	if err != nil {
		return Plan{}, err
	}
	return plan, nil
}

func connectionPlanDigest(request ConnectionPlanRequest, endpoint string, plan Plan) (string, error) {
	plan.Digest = ""
	payload := struct {
		LibraryID     string            `json:"libraryId"`
		DeploymentKey string            `json:"deploymentKey"`
		Endpoint      string            `json:"endpoint"`
		SourceRemap   map[string]string `json:"sourceRemap"`
		PathRemap     map[string]string `json:"pathRemap"`
		Plan          Plan              `json:"plan"`
	}{request.LibraryID, request.DeploymentKey, endpoint, request.SourceRemap, request.PathRemap, plan}
	hash := sha256.New()
	if err := json.NewEncoder(hash).Encode(payload); err != nil {
		return "", fmt.Errorf("digest connected Stash plan: %w", err)
	}
	return hex.EncodeToString(hash.Sum(nil)), nil
}

func SummarizeConnectionPlan(plan Plan) ConnectionPreview {
	return ConnectionPreview{SourceVersion: plan.SourceVersion, Digest: plan.Digest,
		Creates: len(plan.Creates), Associations: len(plan.Associations), Remaps: len(plan.Remaps),
		Ambiguities: len(plan.Ambiguities), Exclusions: countActions(plan.Exclusions), Unsupported: len(plan.Unsupported),
		PendingVerification: pendingVerificationCount(plan),
		ExclusionGroups:     summarizeConnectionActions(plan.Exclusions)}
}

func countActions(actions []Action) int {
	total := 0
	for _, action := range actions {
		total += max(1, action.count)
	}
	return total
}

func summarizeConnectionActions(actions []Action) []ConnectionPreviewGroup {
	groups := map[string]*ConnectionPreviewGroup{}
	for _, action := range actions {
		key := action.Kind + "\x00" + action.Reason
		group := groups[key]
		if group == nil {
			group = &ConnectionPreviewGroup{Kind: action.Kind, Reason: action.Reason, Examples: []string{}}
			groups[key] = group
		}
		group.Count += max(1, action.count)
		if action.Source != "" && len(group.Examples) < 3 {
			duplicate := false
			for _, example := range group.Examples {
				duplicate = duplicate || example == action.Source
			}
			if !duplicate {
				group.Examples = append(group.Examples, action.Source)
			}
		}
	}
	result := make([]ConnectionPreviewGroup, 0, len(groups))
	for _, group := range groups {
		sort.Strings(group.Examples)
		result = append(result, *group)
	}
	sort.Slice(result, func(i, j int) bool {
		if result[i].Kind != result[j].Kind {
			return result[i].Kind < result[j].Kind
		}
		return result[i].Reason < result[j].Reason
	})
	return result
}

func (service *Service) ImportConnection(ctx context.Context, request ConnectionApplyRequest) (storage.PortableCatalogImportResult, error) {
	plan, err := service.PlanConnection(ctx, request.ConnectionPlanRequest)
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

func (service *Service) connectionClient(endpoint, apiKey string) (stashGraphQLClient, error) {
	endpoint, apiKey = strings.TrimSpace(endpoint), strings.TrimSpace(apiKey)
	parsed, err := url.Parse(endpoint)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.Fragment != "" || parsed.RawQuery != "" || len(endpoint) > 2048 || apiKey == "" || len(apiKey) > 4096 {
		return stashGraphQLClient{}, fmt.Errorf("%w: endpoint and API key are required", ErrStashConnection)
	}
	if service.httpClient == nil {
		return stashGraphQLClient{}, fmt.Errorf("%w: HTTP client is unavailable", ErrStashConnection)
	}
	if !strings.EqualFold(pathBase(parsed.Path), "graphql") {
		parsed.Path = strings.TrimRight(parsed.Path, "/") + "/graphql"
		parsed.RawPath = ""
	}
	return stashGraphQLClient{endpoint: parsed.String(), apiKey: apiKey, client: service.httpClient}, nil
}

func pathBase(value string) string {
	value = strings.TrimRight(value, "/")
	if index := strings.LastIndexByte(value, '/'); index >= 0 {
		return value[index+1:]
	}
	return value
}

func normalizeStashVersion(value string) string {
	value = strings.TrimSpace(value)
	if value != "" && !strings.HasPrefix(value, "v") {
		value = "v" + value
	}
	return value
}

func (client stashGraphQLClient) query(ctx context.Context, operation, query string, variables any, destination any) error {
	body, err := json.Marshal(map[string]any{"operationName": operation, "query": query, "variables": variables})
	if err != nil {
		return err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, client.endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("%w: build request", ErrStashConnection)
	}
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Accept", "application/json")
	request.Header.Set("ApiKey", client.apiKey)
	response, err := client.client.Do(request)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashUnavailable)
	}
	defer response.Body.Close()
	if response.StatusCode == http.StatusUnauthorized || response.StatusCode == http.StatusForbidden {
		return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashAuthentication)
	}
	if response.StatusCode != http.StatusOK {
		return fmt.Errorf("%w: %w (HTTP %d)", ErrStashConnection, ErrStashUnavailable, response.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(response.Body, maxGraphQLResponseSize+1))
	if err != nil || len(data) > maxGraphQLResponseSize {
		return fmt.Errorf("%w: response is invalid or too large", ErrStashConnection)
	}
	var envelope graphQLResponse
	if json.Unmarshal(data, &envelope) != nil || len(envelope.Data) == 0 {
		return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashSchema)
	}
	if len(envelope.Errors) != 0 {
		for _, graphQLError := range envelope.Errors {
			message := strings.ToLower(graphQLError.Message)
			if strings.Contains(message, "unauthorized") || strings.Contains(message, "authentication") ||
				strings.Contains(message, "forbidden") || strings.Contains(message, "api key") {
				return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashAuthentication)
			}
		}
		return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashSchema)
	}
	if err := json.Unmarshal(envelope.Data, destination); err != nil {
		return fmt.Errorf("%w: %w", ErrStashConnection, ErrStashSchema)
	}
	return nil
}

type apiStashID struct {
	Endpoint string `json:"endpoint"`
	StashID  string `json:"stash_id"`
}

type apiNamed struct {
	Name string `json:"name"`
}

type apiEntity struct {
	ID             string       `json:"id"`
	Name           string       `json:"name"`
	Disambiguation string       `json:"disambiguation"`
	Details        string       `json:"details"`
	Description    string       `json:"description"`
	Synopsis       string       `json:"synopsis"`
	Aliases        []string     `json:"aliases"`
	AliasList      []string     `json:"alias_list"`
	StashIDs       []apiStashID `json:"stash_ids"`
	ParentStudio   *apiNamed    `json:"parent_studio"`
}

type apiScene struct {
	ID         string       `json:"id"`
	Title      string       `json:"title"`
	Details    string       `json:"details"`
	URLs       []string     `json:"urls"`
	StashIDs   []apiStashID `json:"stash_ids"`
	Studio     *apiNamed    `json:"studio"`
	Performers []apiNamed   `json:"performers"`
	Tags       []apiNamed   `json:"tags"`
	Files      []struct {
		Path       string  `json:"path"`
		Duration   float64 `json:"duration"`
		VideoCodec string  `json:"video_codec"`
		AudioCodec string  `json:"audio_codec"`
		Format     string  `json:"format"`
		Width      int64   `json:"width"`
		Height     int64   `json:"height"`
		BitRate    int64   `json:"bit_rate"`
	} `json:"files"`
}

func (client stashGraphQLClient) readCatalog(ctx context.Context, version string) (parsedExport, error) {
	if client.budget == nil {
		client.budget = &connectedImportBudget{}
	}
	parsed := parsedExport{manifest: manifest{StashVersion: version, LocalIDs: map[string]string{}},
		entries: map[string][]byte{}, entities: map[storage.CatalogEntityKind]map[string][]namedEntity{}}
	for _, kind := range []storage.CatalogEntityKind{storage.CatalogEntityPerformer, storage.CatalogEntityStudio,
		storage.CatalogEntityTag, storage.CatalogEntityGroup} {
		parsed.entities[kind] = map[string][]namedEntity{}
	}
	entityQueries := []struct {
		operation, query, field, itemField string
		kind                               storage.CatalogEntityKind
	}{
		{"VelvetStashPerformers", `query VelvetStashPerformers($page: Int!, $perPage: Int!) { findPerformers(filter: {page: $page, per_page: $perPage}) { count performers { id name disambiguation details alias_list stash_ids { endpoint stash_id } } } }`, "findPerformers", "performers", storage.CatalogEntityPerformer},
		{"VelvetStashStudios", `query VelvetStashStudios($page: Int!, $perPage: Int!) { findStudios(filter: {page: $page, per_page: $perPage}) { count studios { id name details aliases parent_studio { name } stash_ids { endpoint stash_id } } } }`, "findStudios", "studios", storage.CatalogEntityStudio},
		{"VelvetStashTags", `query VelvetStashTags($page: Int!, $perPage: Int!) { findTags(filter: {page: $page, per_page: $perPage}) { count tags { id name description aliases } } }`, "findTags", "tags", storage.CatalogEntityTag},
		{"VelvetStashGroups", `query VelvetStashGroups($page: Int!, $perPage: Int!) { findGroups(filter: {page: $page, per_page: $perPage}) { count groups { id name synopsis } } }`, "findGroups", "groups", storage.CatalogEntityGroup},
	}
	for _, query := range entityQueries {
		items, err := fetchPaged[apiEntity](ctx, client, query.operation, query.query, query.field, query.itemField)
		if err != nil {
			return parsedExport{}, fmt.Errorf("%s: %w", query.operation, err)
		}
		for _, item := range items {
			if strings.TrimSpace(item.ID) == "" || strings.TrimSpace(item.Name) == "" {
				continue
			}
			folder := string(query.kind) + "s"
			if query.kind == storage.CatalogEntityGroup {
				folder = "movies"
			}
			file := folder + "/" + item.ID + ".json"
			details := item.Details
			if details == "" {
				details = item.Description
			}
			if details == "" {
				details = item.Synopsis
			}
			aliases := item.Aliases
			if len(aliases) == 0 {
				aliases = item.AliasList
			}
			parent := ""
			if item.ParentStudio != nil {
				parent = item.ParentStudio.Name
			}
			entity := entityJSON{Name: item.Name, Disambiguation: item.Disambiguation, Details: details,
				ParentStudio: parent, Aliases: aliases, StashIDs: convertStashIDs(item.StashIDs), CustomFields: map[string]any{}}
			parsed.manifest.LocalIDs[file] = item.ID
			parsed.entities[query.kind][strings.ToLower(strings.TrimSpace(item.Name))] = append(
				parsed.entities[query.kind][strings.ToLower(strings.TrimSpace(item.Name))], namedEntity{file: file, data: entity})
			encoded, _ := json.Marshal(entity)
			if err := client.budget.charge(len(encoded)); err != nil {
				return parsedExport{}, err
			}
			parsed.entries[file] = encoded
		}
	}
	sceneQuery := `query VelvetStashScenes($page: Int!, $perPage: Int!) { findScenes(filter: {page: $page, per_page: $perPage}) { count scenes { id title details urls stash_ids { endpoint stash_id } studio { name } performers { name } tags { name } files { path duration video_codec audio_codec format width height bit_rate } } } }`
	scenes, err := fetchPaged[apiScene](ctx, client, "VelvetStashScenes", sceneQuery, "findScenes", "scenes")
	if err != nil {
		return parsedExport{}, fmt.Errorf("VelvetStashScenes: %w", err)
	}
	for _, item := range scenes {
		if strings.TrimSpace(item.ID) == "" {
			continue
		}
		file := "scenes/" + item.ID + ".json"
		scene := sceneJSON{Title: item.Title, Details: item.Details, URLs: item.URLs,
			StashIDs: convertStashIDs(item.StashIDs), Performers: names(item.Performers), Tags: names(item.Tags),
			CustomFields: map[string]any{}, Markers: []markerJSON{}}
		if item.Studio != nil {
			scene.Studio = item.Studio.Name
		}
		for _, rendition := range item.Files {
			if strings.TrimSpace(rendition.Path) != "" {
				scene.Files = append(scene.Files, rendition.Path)
			}
		}
		if strings.TrimSpace(item.Title) == "" {
			parsed.untitled = append(parsed.untitled, untitledSceneName(file, scene))
			continue
		}
		if len(item.Files) != 0 {
			first := item.Files[0]
			scene.File = sceneFileJSON{Duration: strconv.FormatFloat(first.Duration, 'f', -1, 64), VideoCodec: first.VideoCodec,
				AudioCodec: first.AudioCodec, Format: first.Format, Width: first.Width, Height: first.Height, Bitrate: first.BitRate}
		}
		parsed.manifest.LocalIDs[file] = item.ID
		parsed.scenes = append(parsed.scenes, namedScene{file: file, data: scene})
		encoded, _ := json.Marshal(scene)
		if err := client.budget.charge(len(encoded)); err != nil {
			return parsedExport{}, err
		}
		parsed.entries[file] = encoded
	}
	if parsed.unreadMarkers, err = client.countMarkers(ctx); err != nil {
		return parsedExport{}, fmt.Errorf("VelvetStashMarkers: %w", err)
	}
	manifestBytes, _ := json.Marshal(parsed.manifest)
	if err := client.budget.charge(len(manifestBytes)); err != nil {
		return parsedExport{}, err
	}
	parsed.entries["velvet-manifest.json"] = manifestBytes
	return parsed, nil
}

func (client stashGraphQLClient) countMarkers(ctx context.Context) (int, error) {
	var payload struct {
		Markers struct {
			Count int `json:"count"`
		} `json:"findSceneMarkers"`
	}
	err := client.query(ctx, "VelvetStashMarkers", `query VelvetStashMarkers($page: Int!, $perPage: Int!) { findSceneMarkers(filter: {page: $page, per_page: $perPage}) { count } }`,
		map[string]int{"page": 1, "perPage": 1}, &payload)
	return max(0, payload.Markers.Count), err
}

func fetchPaged[T any](ctx context.Context, client stashGraphQLClient, operation, query, resultField, itemField string) ([]T, error) {
	if client.budget == nil {
		client.budget = &connectedImportBudget{}
	}
	count, first, err := fetchPage[T](ctx, client, operation, query, resultField, itemField, 1)
	if err != nil {
		return nil, err
	}
	pageCount := (count + stashPageSize - 1) / stashPageSize
	if pageCount == 0 {
		if len(first) != 0 {
			return nil, fmt.Errorf("%w: inconsistent %s count", ErrStashConnection, resultField)
		}
		return []T{}, nil
	}
	if expected := min(stashPageSize, count); len(first) != expected {
		return nil, fmt.Errorf("%w: incomplete %s result", ErrStashConnection, resultField)
	}
	pages := make([][]T, pageCount)
	pages[0] = first
	if pageCount > 1 {
		workerCount := min(stashPageConcurrency, pageCount-1)
		workContext, cancel := context.WithCancel(ctx)
		defer cancel()
		jobs := make(chan int)
		var workers sync.WaitGroup
		var failure error
		var failureOnce sync.Once
		fail := func(err error) {
			failureOnce.Do(func() {
				failure = err
				cancel()
			})
		}
		workers.Add(workerCount)
		for range workerCount {
			go func() {
				defer workers.Done()
				for page := range jobs {
					pageCountValue, items, pageErr := fetchPage[T](workContext, client, operation, query, resultField, itemField, page)
					if pageErr != nil {
						fail(pageErr)
						return
					}
					expected := min(stashPageSize, count-(page-1)*stashPageSize)
					if pageCountValue != count || len(items) != expected {
						fail(fmt.Errorf("%w: %s changed while it was being read", ErrStashConnection, resultField))
						return
					}
					pages[page-1] = items
				}
			}()
		}
	feedPages:
		for page := 2; page <= pageCount; page++ {
			select {
			case jobs <- page:
			case <-workContext.Done():
				break feedPages
			}
		}
		close(jobs)
		workers.Wait()
		if failure != nil {
			return nil, failure
		}
		if err := workContext.Err(); err != nil {
			return nil, err
		}
	}
	result := make([]T, 0, count)
	for _, page := range pages {
		result = append(result, page...)
	}
	return result, nil
}

func fetchPage[T any](ctx context.Context, client stashGraphQLClient, operation, query, resultField, itemField string, page int) (int, []T, error) {
	var payload map[string]json.RawMessage
	if err := client.query(ctx, operation, query, map[string]int{"page": page, "perPage": stashPageSize}, &payload); err != nil {
		return 0, nil, err
	}
	var pageResult struct {
		Count int `json:"count"`
	}
	container, ok := payload[resultField]
	if !ok || json.Unmarshal(container, &pageResult) != nil || pageResult.Count < 0 || pageResult.Count > maxConnectedRecords {
		return 0, nil, fmt.Errorf("%w: invalid %s result", ErrStashConnection, resultField)
	}
	var raw map[string]json.RawMessage
	if json.Unmarshal(container, &raw) != nil {
		return 0, nil, fmt.Errorf("%w: invalid page", ErrStashConnection)
	}
	var items []T
	if err := client.budget.charge(len(raw[itemField])); err != nil {
		return 0, nil, err
	}
	if json.Unmarshal(raw[itemField], &items) != nil || len(items) > stashPageSize {
		return 0, nil, fmt.Errorf("%w: invalid %s items", ErrStashConnection, itemField)
	}
	return pageResult.Count, items, nil
}

func convertStashIDs(values []apiStashID) []stashID {
	result := make([]stashID, 0, len(values))
	for _, value := range values {
		result = append(result, stashID{Endpoint: value.Endpoint, StashID: value.StashID})
	}
	return result
}

func names(values []apiNamed) []string {
	result := make([]string, 0, len(values))
	for _, value := range values {
		if strings.TrimSpace(value.Name) != "" {
			result = append(result, value.Name)
		}
	}
	return result
}
