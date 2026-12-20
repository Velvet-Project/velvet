package extensions

import (
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
	"github.com/Velvet-Project/velvet-server/internal/langtag"
)

const ContractVersion = "v1"

var identifierPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[.-][a-z0-9]+)*$`)
var migrationPattern = regexp.MustCompile(`^[0-9]{14}_[a-z][a-z0-9_]{0,79}$`)
var executablePattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,159}$`)

// resourceContractPattern is `<resource>.v<N>`: a declared resource name and
// one positive integer version without leading zeros.
var resourceContractPattern = regexp.MustCompile(`^([a-z][a-z0-9]*(?:[.-][a-z0-9]+)*)\.v([1-9][0-9]{0,3})$`)

const maximumResourceContracts = 16

type Permission string

const (
	PermissionCatalogRead        Permission = "catalog:read"
	PermissionCatalogWrite       Permission = "catalog:write"
	PermissionEventsRead         Permission = "events:read"
	PermissionTasksRun           Permission = "tasks:run"
	PermissionResourcesWrite     Permission = "resources:write"
	PermissionUserData           Permission = "user-data:store"
	PermissionHTTPFetch          Permission = "http-fetch:allowlist"
	PermissionProviderCredential Permission = "secret:provider-credential"
	// PermissionProtocolServe lets a plugin answer a client protocol under
	// the path prefixes its manifest's protocol block declares (protocol.go).
	PermissionProtocolServe Permission = "protocol:serve"
)

var allowedPermissions = map[Permission]struct{}{
	PermissionCatalogRead: {}, PermissionCatalogWrite: {}, PermissionEventsRead: {}, PermissionTasksRun: {},
	PermissionResourcesWrite: {}, PermissionUserData: {},
	PermissionHTTPFetch: {}, PermissionProviderCredential: {}, PermissionProtocolServe: {},
}

type Limits struct {
	TimeoutSeconds     int   `json:"timeoutSeconds"`
	MaxConcurrentTasks int   `json:"maxConcurrentTasks"`
	MaxEventRetries    int   `json:"maxEventRetries"`
	MaxStorageBytes    int64 `json:"maxStorageBytes"`
	MaxResponseBytes   int64 `json:"maxResponseBytes"`
}

// Manifest is an extension's reviewed declaration. ResourceContracts lists, per
// declared resource, the versioned host contracts the extension serves; a
// resource without an entry serves only its first contract version.
type Manifest struct {
	PrivateStorage *PrivateStorage `json:"privateStorage,omitempty"`
	ID             string          `json:"id"`
	Name           string          `json:"name"`
	Version        string          `json:"version"`
	ContractRange  string          `json:"contractRange"`
	// Distribution is empty for a server (WASM) extension or "client-plugin".
	Distribution      string              `json:"distribution,omitempty"`
	Executable        string              `json:"executable"`
	Permissions       []Permission        `json:"permissions"`
	Events            []string            `json:"events"`
	Tasks             []string            `json:"tasks"`
	Routes            []string            `json:"routes"`
	Resources         []string            `json:"resources"`
	ResourceContracts map[string][]string `json:"resourceContracts,omitempty"`
	// IdentityURLs are profile URL patterns ("https://host/path/{id}") on the
	// plugin's own broker hosts. Core reads another provider's performer URLs
	// through them to link the performer to this plugin's provider.
	IdentityURLs         []string               `json:"identityUrls,omitempty"`
	Migrations           []Migration            `json:"migrations,omitempty"`
	HTTPBroker           *HTTPBrokerDeclaration `json:"httpBroker,omitempty"`
	RequiredBrokers      []BrokerCapability     `json:"requiredBrokers,omitempty"`
	DatabaseRequirements []DatabaseRequirement  `json:"databaseRequirements,omitempty"`
	SensitiveData        bool                   `json:"sensitiveData,omitempty"`
	// Protocol declares the client protocol a protocol:serve plugin answers.
	Protocol *ProtocolDeclaration `json:"protocol,omitempty"`
	// ConnectionOptions are a metadata provider's per-connection switches.
	ConnectionOptions []ConnectionOption `json:"connectionOptions,omitempty"`
	// TitleLanguage is the BCP 47 language of the titles a metadata provider
	// returns, such as its marker titles. Empty is undetermined.
	TitleLanguage string `json:"titleLanguage,omitempty"`
	Limits        Limits `json:"limits"`
}

// HTTPBrokerDeclaration is an extension's outbound HTTP policy. A metadata
// provider may set ProviderEndpointHosts: for one invocation on behalf of one
// provider, the broker then also allows the provider's endpoint host and
// image hosts that an administrator approved for that provider. AllowedHosts
// may then be empty. Credentials reach only AllowedHosts and the approved
// endpoint host, never image hosts.
type HTTPBrokerDeclaration struct {
	AllowedHosts          []string `json:"allowedHosts"`
	ProviderEndpointHosts bool     `json:"providerEndpointHosts,omitempty"`
	AllowedMethods        []string `json:"allowedMethods"`
	CredentialHandles     []string `json:"credentialHandles"`
	MaxRequests           int      `json:"maxRequests"`
	MaxRequestBytes       int64    `json:"maxRequestBytes"`
	MaxResponseBytes      int64    `json:"maxResponseBytes"`
	TimeoutSeconds        int      `json:"timeoutSeconds"`
	MaxRedirects          int      `json:"maxRedirects"`
	// CredentialPlacements say where the broker sends a metadata provider's
	// credential for a declared handle: a request header (with an optional
	// value prefix) or a query parameter.
	CredentialPlacements []CredentialPlacement `json:"credentialPlacements,omitempty"`
	// RequestPacing spaces the extension's requests to a host across every
	// invocation.
	RequestPacing []RequestPacing `json:"requestPacing,omitempty"`
	// AdministratorBaseURL says the provider endpoint is a base URL an
	// administrator enters for a self-hosted service. Requests to its host
	// stay under its path and follow no redirects. It requires
	// ProviderEndpointHosts and MaxRedirects 0.
	AdministratorBaseURL bool `json:"administratorBaseUrl,omitempty"`
	// AdministratorBaseURLLocalNetwork lets an administrator who confirms it
	// point the base URL at the local network. It requires AdministratorBaseURL.
	AdministratorBaseURLLocalNetwork bool `json:"administratorBaseUrlLocalNetwork,omitempty"`
}

// ConnectionOption is a metadata provider's per-connection switch, off by
// default; Core sends the enabled keys to the plugin.
type ConnectionOption struct {
	Key         string `json:"key"`
	Label       string `json:"label"`
	Description string `json:"description,omitempty"`
}

var connectionOptionKeyPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,39}$`)

// CredentialPlacement sends the credential bound to Handle in exactly one of
// Header (as Prefix + credential) or Query.
type CredentialPlacement struct {
	Handle string `json:"handle"`
	Header string `json:"header,omitempty"`
	Query  string `json:"query,omitempty"`
	Prefix string `json:"prefix,omitempty"`
}

// RequestPacing is the minimum interval between requests to Host.
type RequestPacing struct {
	Host          string `json:"host"`
	MinIntervalMS int    `json:"minIntervalMs"`
}

const (
	maximumCredentialPlacements = 8
	maximumRequestIntervalMS    = 60000
)

// MinRequestIntervals returns the declared pacing as broker policy.
func (declaration HTTPBrokerDeclaration) MinRequestIntervals() map[string]time.Duration {
	if len(declaration.RequestPacing) == 0 {
		return nil
	}
	intervals := make(map[string]time.Duration, len(declaration.RequestPacing))
	for _, pacing := range declaration.RequestPacing {
		intervals[pacing.Host] = time.Duration(pacing.MinIntervalMS) * time.Millisecond
	}
	return intervals
}

// Migration identifies an extension-owned, timestamp-ordered task. Velvet never
// accepts SQL here: the extension migrates only its namespaced data directory.
type Migration struct {
	ID   string `json:"id"`
	Task string `json:"task"`
}

// PackageEnvelope preserves integrity; legacy signing properties are ignored.
type PackageEnvelope struct {
	Manifest   json.RawMessage `json:"manifest"`
	Executable string          `json:"executable"`
	Digest     string          `json:"digest"`
}

// VerifyPackage validates the digest and manifest before administrator review.
func VerifyPackage(payload []byte) (Manifest, []byte, string, error) {
	var envelope PackageEnvelope
	if err := json.Unmarshal(payload, &envelope); err != nil {
		return Manifest{}, nil, "", fmt.Errorf("decode extension package: %w", err)
	}
	executable, err := base64.StdEncoding.DecodeString(envelope.Executable)
	if err != nil || len(executable) == 0 || len(executable) > 64<<20 {
		return Manifest{}, nil, "", errors.New("extension executable payload is invalid")
	}
	hash := sha256.New()
	_, _ = hash.Write(envelope.Manifest)
	_, _ = hash.Write([]byte{0})
	_, _ = hash.Write(executable)
	digestBytes := hash.Sum(nil)
	digestText := hex.EncodeToString(digestBytes)
	if digestText != strings.ToLower(envelope.Digest) {
		return Manifest{}, nil, "", errors.New("extension package digest does not match its payload")
	}
	var manifest Manifest
	if err := json.Unmarshal(envelope.Manifest, &manifest); err != nil {
		return Manifest{}, nil, "", fmt.Errorf("decode extension manifest: %w", err)
	}
	if err := ValidateManifest(manifest); err != nil {
		return Manifest{}, nil, "", err
	}
	if manifest.Distribution == DistributionClientPlugin {
		if _, err := clientbundle.Parse(executable); err != nil {
			return Manifest{}, nil, "", fmt.Errorf("verify client plugin bundle: %w", err)
		}
	}
	return manifest, executable, digestText, nil
}

const (
	// DistributionClientPlugin marks a package of browser files served by Web; nothing runs it in Core.
	DistributionClientPlugin = "client-plugin"
	ClientBundleExecutable   = "client.bundle"
)

// clientPluginLimits is what the registry stores for a client plugin: the
// smallest valid limits, never used because nothing runs it.
var clientPluginLimits = Limits{TimeoutSeconds: 1, MaxConcurrentTasks: 1, MaxResponseBytes: 1024}

func ValidateManifest(manifest Manifest) error {
	if !validPrivateStorage(manifest) {
		return errors.New("unsupported private storage declaration")
	}
	switch manifest.Distribution {
	case "":
	case DistributionClientPlugin:
		return validateClientManifest(manifest)
	default:
		return errors.New("extension distribution is invalid")
	}
	if !identifierPattern.MatchString(manifest.ID) || len(manifest.ID) > 160 || strings.TrimSpace(manifest.Name) == "" ||
		len(manifest.Name) > 160 || strings.TrimSpace(manifest.Version) == "" || len(manifest.Version) > 80 ||
		manifest.ContractRange != ContractVersion || !executablePattern.MatchString(manifest.Executable) ||
		!strings.HasSuffix(manifest.Executable, ".wasm") {
		return errors.New("extension manifest identity or contract is invalid")
	}
	if manifest.Limits.TimeoutSeconds < 1 || manifest.Limits.TimeoutSeconds > 300 ||
		manifest.Limits.MaxConcurrentTasks < 1 || manifest.Limits.MaxConcurrentTasks > 8 ||
		manifest.Limits.MaxEventRetries < 0 || manifest.Limits.MaxEventRetries > 10 ||
		manifest.Limits.MaxStorageBytes < 0 || manifest.Limits.MaxStorageBytes > 1<<40 ||
		manifest.Limits.MaxResponseBytes < 1024 || manifest.Limits.MaxResponseBytes > 16<<20 {
		return errors.New("extension manifest limits are invalid")
	}
	if !validPermissions(manifest.Permissions) || !validNames(manifest.Events, 100) ||
		!validNames(manifest.Tasks, 100) || !validNames(manifest.Resources, 100) ||
		!validResourceContracts(manifest.ResourceContracts, manifest.Resources) ||
		!validRoutes(manifest.Routes) || !validMigrations(manifest.Migrations, manifest.Tasks) ||
		!validHTTPBroker(manifest) || !validIdentityURLs(manifest) || !validHostRequirements(manifest) ||
		!validConnectionOptions(manifest) || !validTitleLanguage(manifest) || validateProtocol(manifest) != nil {
		return errors.New("extension manifest capabilities are invalid")
	}
	return nil
}

// validateClientManifest accepts only identity, the client contract and its bundle slot.
func validateClientManifest(manifest Manifest) error {
	if !identifierPattern.MatchString(manifest.ID) || len(manifest.ID) > 160 || strings.TrimSpace(manifest.Name) == "" ||
		len(manifest.Name) > 160 || strings.TrimSpace(manifest.Version) == "" || len(manifest.Version) > 80 ||
		manifest.ContractRange != clientbundle.Contract || manifest.Executable != ClientBundleExecutable {
		return errors.New("client plugin manifest identity or contract is invalid")
	}
	if len(manifest.Permissions)+len(manifest.Events)+len(manifest.Tasks)+len(manifest.Routes)+
		len(manifest.Resources)+len(manifest.ResourceContracts)+len(manifest.IdentityURLs)+len(manifest.Migrations)+
		len(manifest.RequiredBrokers)+len(manifest.DatabaseRequirements)+len(manifest.ConnectionOptions) != 0 ||
		manifest.HTTPBroker != nil || manifest.SensitiveData || manifest.TitleLanguage != "" ||
		(manifest.Limits != Limits{} && manifest.Limits != clientPluginLimits) {
		return errors.New("client plugin manifest declares capabilities")
	}
	return nil
}

// validTitleLanguage accepts a canonical BCP 47 tag on a metadata provider.
func validTitleLanguage(manifest Manifest) bool {
	if manifest.TitleLanguage == "" {
		return true
	}
	tag, ok := langtag.Normalize(manifest.TitleLanguage)
	return ok && tag == manifest.TitleLanguage && containsString(manifest.Resources, MetadataProviderResource)
}

// validIdentityURLs accepts at most four https patterns on the manifest's own
// broker hosts, each ending in a single {id} path segment.
func validIdentityURLs(manifest Manifest) bool {
	if len(manifest.IdentityURLs) == 0 {
		return true
	}
	if len(manifest.IdentityURLs) > 4 || manifest.HTTPBroker == nil ||
		!containsString(manifest.Resources, MetadataProviderResource) {
		return false
	}
	for _, pattern := range manifest.IdentityURLs {
		if strings.Count(pattern, "{id}") != 1 || !strings.HasSuffix(pattern, "/{id}") {
			return false
		}
		parsed, err := url.Parse(strings.TrimSuffix(pattern, "{id}"))
		if err != nil || parsed.Scheme != "https" || parsed.User != nil || parsed.Port() != "" ||
			parsed.RawQuery != "" || parsed.Fragment != "" ||
			!containsString(manifest.HTTPBroker.AllowedHosts, strings.ToLower(parsed.Hostname())) {
			return false
		}
	}
	return true
}

func validHTTPBroker(manifest Manifest) bool {
	hasHTTPPermission := permissionsSubset([]Permission{PermissionHTTPFetch}, manifest.Permissions)
	hasCredentialPermission := permissionsSubset([]Permission{PermissionProviderCredential}, manifest.Permissions)
	if manifest.HTTPBroker == nil {
		return !hasHTTPPermission && !hasCredentialPermission
	}
	declaration := manifest.HTTPBroker
	if !hasHTTPPermission || (len(declaration.CredentialHandles) > 0) != hasCredentialPermission ||
		len(declaration.CredentialHandles) > 32 ||
		(declaration.ProviderEndpointHosts && !containsString(manifest.Resources, MetadataProviderResource)) {
		return false
	}
	seenHandles := make(map[string]struct{}, len(declaration.CredentialHandles))
	for _, handle := range declaration.CredentialHandles {
		if !extensionbroker.ValidCredentialHandle(handle) {
			return false
		}
		if _, duplicate := seenHandles[handle]; duplicate {
			return false
		}
		seenHandles[handle] = struct{}{}
	}
	if !validCredentialPlacements(manifest, seenHandles) || !validRequestPacing(declaration.RequestPacing) ||
		(declaration.AdministratorBaseURL && (!declaration.ProviderEndpointHosts || declaration.MaxRedirects != 0)) ||
		(declaration.AdministratorBaseURLLocalNetwork && !declaration.AdministratorBaseURL) {
		return false
	}
	return extensionbroker.ValidatePolicy(extensionbroker.Policy{ExtensionID: manifest.ID,
		AllowedHosts: declaration.AllowedHosts, ProviderEndpointHosts: declaration.ProviderEndpointHosts,
		AllowedMethods: declaration.AllowedMethods, MaxRequests: declaration.MaxRequests,
		MaxRequestBytes: declaration.MaxRequestBytes, MaxResponseBytes: declaration.MaxResponseBytes,
		Timeout: time.Duration(declaration.TimeoutSeconds) * time.Second, MaxRedirects: declaration.MaxRedirects,
		MinRequestIntervals: declaration.MinRequestIntervals()}) == nil
}

// validCredentialPlacements accepts placements only for a metadata provider,
// each for one of its declared handles other than Core's reserved ones.
func validCredentialPlacements(manifest Manifest, handles map[string]struct{}) bool {
	placements := manifest.HTTPBroker.CredentialPlacements
	if len(placements) == 0 {
		return true
	}
	if len(placements) > maximumCredentialPlacements || !containsString(manifest.Resources, MetadataProviderResource) {
		return false
	}
	seen := make(map[string]struct{}, len(placements))
	for _, placement := range placements {
		_, declared := handles[placement.Handle]
		_, duplicate := seen[placement.Handle]
		if !declared || duplicate || reservedMetadataCredentialHandle(placement.Handle) ||
			(placement.Header == "") == (placement.Query == "") || len(placement.Prefix) > 32 ||
			strings.ContainsFunc(placement.Prefix, func(r rune) bool { return r < 0x20 || r == 0x7f }) {
			return false
		}
		if placement.Header != "" && (placement.Header != strings.TrimSpace(placement.Header) ||
			!extensionbroker.ValidCredentialHeaderName(placement.Header)) {
			return false
		}
		if placement.Query != "" && (placement.Prefix != "" || !extensionbroker.ValidQueryCredentialName(placement.Query)) {
			return false
		}
		seen[placement.Handle] = struct{}{}
	}
	return true
}

func validRequestPacing(values []RequestPacing) bool {
	if len(values) > 16 {
		return false
	}
	seen := make(map[string]struct{}, len(values))
	for _, pacing := range values {
		if _, duplicate := seen[pacing.Host]; duplicate || !extensionbroker.ValidHostName(pacing.Host) ||
			pacing.MinIntervalMS < 1 || pacing.MinIntervalMS > maximumRequestIntervalMS {
			return false
		}
		seen[pacing.Host] = struct{}{}
	}
	return true
}

func validMigrations(values []Migration, tasks []string) bool {
	if len(values) > 1000 {
		return false
	}
	allowedTasks := make(map[string]struct{}, len(tasks))
	for _, task := range tasks {
		allowedTasks[task] = struct{}{}
	}
	previous := ""
	for _, migration := range values {
		if !migrationPattern.MatchString(migration.ID) || migration.ID <= previous {
			return false
		}
		if _, exists := allowedTasks[migration.Task]; !exists {
			return false
		}
		previous = migration.ID
	}
	return true
}

func validPermissions(values []Permission) bool {
	seen := map[Permission]struct{}{}
	for _, value := range values {
		if _, allowed := allowedPermissions[value]; !allowed {
			return false
		}
		if _, duplicate := seen[value]; duplicate {
			return false
		}
		seen[value] = struct{}{}
	}
	return len(values) <= len(allowedPermissions)
}

func validNames(values []string, maximum int) bool {
	if len(values) > maximum {
		return false
	}
	seen := map[string]struct{}{}
	for _, value := range values {
		if !identifierPattern.MatchString(value) || len(value) > 160 {
			return false
		}
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}

// validResourceContracts accepts only contracts named after the declared
// resource they belong to, each listed once, with a bounded count.
func validResourceContracts(values map[string][]string, resources []string) bool {
	if values == nil {
		return true
	}
	if len(values) == 0 || len(values) > len(resources) {
		return false
	}
	for resource, contracts := range values {
		if !containsString(resources, resource) || len(contracts) == 0 || len(contracts) > maximumResourceContracts {
			return false
		}
		seen := make(map[string]struct{}, len(contracts))
		for _, contract := range contracts {
			match := resourceContractPattern.FindStringSubmatch(contract)
			if match == nil || match[1] != resource || len(contract) > 180 {
				return false
			}
			if _, duplicate := seen[contract]; duplicate {
				return false
			}
			seen[contract] = struct{}{}
		}
	}
	return true
}

func validRoutes(values []string) bool {
	if len(values) > 50 {
		return false
	}
	seen := map[string]struct{}{}
	for _, value := range values {
		parts := strings.Split(value, "/")
		if len(value) > 240 || len(parts) != 4 || parts[0] != "" || parts[1] != "extensions" ||
			!identifierPattern.MatchString(parts[2]) || !identifierPattern.MatchString(parts[3]) {
			return false
		}
		if _, exists := seen[value]; exists {
			return false
		}
		seen[value] = struct{}{}
	}
	return true
}

type Event struct {
	ID          string          `json:"id"`
	Type        string          `json:"type"`
	Origin      string          `json:"origin"`
	Transaction string          `json:"transaction"`
	OrderingKey string          `json:"orderingKey"`
	Sequence    int64           `json:"sequence"`
	OccurredAt  time.Time       `json:"occurredAt"`
	Payload     json.RawMessage `json:"payload"`
	Trace       []string        `json:"trace"`
}

func (event Event) ValidateFor(extensionID string) error {
	if event.ID == "" || !identifierPattern.MatchString(event.Type) || event.Origin == "" || event.Transaction == "" ||
		event.OrderingKey == "" || event.Sequence < 1 || event.OccurredAt.IsZero() || !json.Valid(event.Payload) ||
		len(event.ID) > 160 || len(event.Type) > 160 || len(event.Origin) > 160 || len(event.Transaction) > 160 ||
		len(event.OrderingKey) > 240 || len(event.Payload) > 1<<20 || len(event.Trace) > MaximumEventTrace {
		return errors.New("extension event is invalid")
	}
	for _, origin := range event.Trace {
		if origin == "" || len(origin) > 160 {
			return errors.New("extension event trace is invalid")
		}
		if origin == extensionID {
			return errors.New("extension event cycle detected")
		}
	}
	return nil
}

func normalizedPermissions(values []Permission) []Permission {
	result := append([]Permission(nil), values...)
	sort.Slice(result, func(i, j int) bool { return result[i] < result[j] })
	return result
}

// validConnectionOptions accepts up to 8 options on a metadata provider, each
// with a unique key and a plain label.
func validConnectionOptions(manifest Manifest) bool {
	options := manifest.ConnectionOptions
	if len(options) == 0 {
		return true
	}
	if len(options) > 8 || !containsString(manifest.Resources, MetadataProviderResource) {
		return false
	}
	seen := make(map[string]struct{}, len(options))
	plain := func(value string, limit int) bool {
		return len(value) <= limit && value == strings.TrimSpace(value) &&
			!strings.ContainsFunc(value, func(r rune) bool { return r < 0x20 || r == 0x7f })
	}
	for _, option := range options {
		if _, duplicate := seen[option.Key]; duplicate || !connectionOptionKeyPattern.MatchString(option.Key) ||
			option.Label == "" || !plain(option.Label, 120) || !plain(option.Description, 300) {
			return false
		}
		seen[option.Key] = struct{}{}
	}
	return true
}
