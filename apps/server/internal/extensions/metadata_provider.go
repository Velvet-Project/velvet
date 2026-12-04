package extensions

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

// The metadata provider contracts are the only seam Core uses to ask a
// plugin to fetch metadata. The plugin only fetches: Core sends one typed
// request for an entity, the plugin performs its outbound HTTP through the
// Core HTTP broker (exact manifest hosts plus, when declared, the provider
// hosts an administrator approved; Core-bound credential), and answers with
// raw provider claims or review candidates in a typed, size-bounded envelope.
// Matching decisions, evidence, review, merge, and catalog truth stay in
// Core; the plugin never sees credentials, database handles, customer paths,
// or Core identifiers.
//
// MetadataProviderContract (metadata-provider.v1) carries fetch.
// MetadataProviderContractV2 (metadata-provider.v2) adds candidate_images,
// which resolves review image URLs for one candidate. Each contract is a
// superset of the one before; Core sends an operation under the oldest
// contract the provider declares that carries it.
//
// A provider declares the reserved MetadataProviderResource, lists the
// contracts it serves under resourceContracts, and holds the
// http-fetch:allowlist grant. A credential is bound for one invocation under
// one of the reserved handles below and injected by the broker only into a
// request to a manifest host or the approved provider endpoint host; the
// plugin chooses the handle (and therefore the header or query scheme), never
// the value. A reviewed manifest may name the header or parameter for its own
// handles with credentialPlacements. A plugin that declares
// MetadataCredentialQueryAPIKey is also told the bound credential's kind, so it
// can pick the handle that kind needs for each request.
const (
	MetadataProviderResource        = "metadata-provider"
	MetadataProviderContract        = "metadata-provider.v1"
	MetadataProviderContractV2      = "metadata-provider.v2"
	MetadataProviderFetch           = "fetch"
	MetadataProviderCandidateImages = "candidate_images"

	// MetadataCredentialBearer injects `Authorization: Bearer <credential>`.
	MetadataCredentialBearer = "provider-bearer"
	// MetadataCredentialAPIKey injects `ApiKey: <credential>`.
	MetadataCredentialAPIKey = "provider-api-key"
	// MetadataCredentialQueryAPIKey appends `api_key=<credential>` to the
	// request's query, for a provider such as TMDB whose v3 API Key is only
	// accepted there. It resolves only for a credential of kind
	// MetadataCredentialKindAPIKey, so no token is ever put in a URL.
	MetadataCredentialQueryAPIKey = "provider-query-api-key"

	// MetadataCredentialKindAPIKey is a credential of exactly 32 hexadecimal
	// characters: TMDB's v3 API Key.
	MetadataCredentialKindAPIKey = "api_key"
	// MetadataCredentialKindBearer is any other credential, such as TMDB's
	// API Read Access Token.
	MetadataCredentialKindBearer = "bearer"

	maximumMetadataEnvelopeBytes = 1 << 20
	maximumMetadataClaims        = 500
	maximumMetadataCandidates    = 100
	maximumMetadataClaimBytes    = 256 << 10
	maximumMetadataEvidenceBytes = 16 << 10
	maximumMetadataImages        = 20
	maximumMetadataImageURLBytes = 2048
	maximumMetadataImageSide     = 100000
	maximumMetadataImageHosts    = 7
)

// metadataProviderContracts lists the contracts oldest first; each is a
// superset of the one before.
var metadataProviderContracts = []string{MetadataProviderContract, MetadataProviderContractV2}

// metadataOperationSince is the index into metadataProviderContracts of the
// first contract carrying each operation.
var metadataOperationSince = map[string]int{MetadataProviderFetch: 0, MetadataProviderCandidateImages: 1}

// Metadata provider outcomes.
const (
	MetadataOutcomeMatched    = "matched"
	MetadataOutcomeCandidates = "candidates"
	MetadataOutcomeNoMatch    = "no_match"
	MetadataOutcomeFailed     = "failed"
)

// Readiness of a plugin that backs a metadata provider.
const (
	MetadataPluginReady        = "ready"
	MetadataPluginNotInstalled = "not_installed"
	MetadataPluginDisabled     = "disabled"
	MetadataPluginIncompatible = "incompatible"
)

// ErrMetadataProviderUnavailable means the backing plugin is not installed,
// not enabled, lacks its grants, or does not serve the contract. Core never
// falls back to a built-in adapter.
var ErrMetadataProviderUnavailable = errors.New("metadata provider plugin unavailable")

// ErrMetadataProviderFailed means the plugin ran but failed, timed out, or
// answered outside the contract.
var ErrMetadataProviderFailed = errors.New("metadata provider plugin failed")

// ErrMetadataProviderUpgradeRequired means the ready plugin does not declare
// a contract that carries the operation. It is a kind of
// ErrMetadataProviderUnavailable.
var ErrMetadataProviderUpgradeRequired = fmt.Errorf("%w: the plugin must be upgraded", ErrMetadataProviderUnavailable)

// ErrMetadataProviderUpdateApprovalRequired means the credential is an API
// Key the running plugin cannot send, while the plugin's update staged for
// review can: approving the update is what makes it work. Nothing
// is sent. It is a kind of ErrMetadataProviderUnavailable.
var ErrMetadataProviderUpdateApprovalRequired = fmt.Errorf("%w: approve the plugin's update to use an API Key",
	ErrMetadataProviderUnavailable)

// needsUpdateApproval reports a credential only the plugin's staged update can
// send: an API Key, a running version without the query handle, and an update
// that declares it. A plugin that never declares the handle is unaffected.
func needsUpdateApproval(plugin MetadataProviderPlugin, credential string) bool {
	return credential != "" && MetadataCredentialKind(credential) == MetadataCredentialKindAPIKey &&
		!containsString(plugin.CredentialHandles, MetadataCredentialQueryAPIKey) &&
		containsString(plugin.PendingCredentialHandles, MetadataCredentialQueryAPIKey)
}

var metadataFailureCodes = map[string]struct{}{
	"authentication_failed": {}, "permission_denied": {}, "rate_limited": {}, "timeout": {},
	"request_invalid": {}, "upstream_unavailable": {}, "provider_failed": {}, "invalid_result": {},
	"unsupported_definition": {}, "provider_budget_exhausted": {}, "result_too_large": {},
}

var metadataFieldPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,79}$`)

// MetadataProviderPlugin is the readiness of one plugin for the contract.
// Contracts are the metadata provider contracts it declares, and
// ProviderEndpointHosts whether it reaches administrator-approved provider
// hosts.
type MetadataProviderPlugin struct {
	ID                    string
	Name                  string
	Version               string
	State                 string
	Contracts             []string
	AllowedHosts          []string
	ProviderEndpointHosts bool
	CredentialHandles     []string
	IdentityURLs          []string
	// CredentialPlacements are the manifest's own credential placements.
	CredentialPlacements []CredentialPlacement
	// AdministratorBaseURL is true when the provider endpoint is an
	// administrator-entered base URL (see HTTPBrokerDeclaration).
	AdministratorBaseURL bool
	// LocalNetwork is true when that base URL may be on the local network.
	LocalNetwork bool
	// ConnectionOptions are the manifest's per-connection switches.
	ConnectionOptions []ConnectionOption
	// TitleLanguage is the manifest's title language, or empty.
	TitleLanguage string
	// PendingCredentialHandles are the credential handles of an update staged
	// for review, which the plugin cannot use until it is approved.
	PendingCredentialHandles []string
}

// MetadataFetchRequest is what Core discloses to the plugin for one fetch.
type MetadataFetchRequest struct {
	Provider      MetadataFetchProvider `json:"provider"`
	Entity        MetadataFetchEntity   `json:"entity"`
	HoldForReview bool                  `json:"holdForReview,omitempty"`
}

// MetadataFetchProvider is the administrator's provider configuration. Key is
// the namespace the plugin must use for external aliases and marker sets; Name
// is the provider's display name for titles and attribution.
type MetadataFetchProvider struct {
	Key             string   `json:"key"`
	Name            string   `json:"name,omitempty"`
	Endpoint        string   `json:"endpoint"`
	AllowedFields   []string `json:"allowedFields"`
	IncludeDrafts   bool     `json:"includeDrafts,omitempty"`
	CredentialBound bool     `json:"credentialBound"`
	// CredentialKind is MetadataCredentialKindAPIKey or
	// MetadataCredentialKindBearer. Core derives it from the bound credential
	// and sends it only to a plugin that declares
	// MetadataCredentialQueryAPIKey; it never sends the value.
	CredentialKind string `json:"credentialKind,omitempty"`
	// Options are the connection options an administrator turned on.
	Options map[string]bool `json:"options,omitempty"`
}

// MetadataCredentialKind is the kind of a bound credential: "api_key" for
// exactly 32 hexadecimal characters, "bearer" for anything else, and "" for
// no credential.
func MetadataCredentialKind(credential string) string {
	if credential == "" {
		return ""
	}
	if len(credential) != 32 {
		return MetadataCredentialKindBearer
	}
	for _, character := range credential {
		if !strings.ContainsRune("0123456789abcdefABCDEF", character) {
			return MetadataCredentialKindBearer
		}
	}
	return MetadataCredentialKindAPIKey
}

// disclosedCredentialKind is the credential kind one plugin is told: only a
// plugin that can choose the query scheme needs it.
func disclosedCredentialKind(plugin MetadataProviderPlugin, credential string) string {
	if !containsString(plugin.CredentialHandles, MetadataCredentialQueryAPIKey) {
		return ""
	}
	return MetadataCredentialKind(credential)
}

// MetadataFetchEntity is the bounded, path-free entity description.
// StashBoxIDs are stash-box scene identities Core already links; Fingerprints
// are present only when the administrator enabled fingerprint matching.
type MetadataFetchEntity struct {
	Kind         string                       `json:"kind"`
	Name         string                       `json:"name"`
	ExternalID   string                       `json:"externalId,omitempty"`
	StashBoxIDs  []string                     `json:"stashBoxIds,omitempty"`
	DurationMS   int64                        `json:"durationMs,omitempty"`
	TitleHints   []string                     `json:"titleHints,omitempty"`
	StudioHints  []string                     `json:"studioHints,omitempty"`
	Fingerprints [][]MetadataFetchFingerprint `json:"fingerprints,omitempty"`
	Cursor       string                       `json:"cursor,omitempty"`
}

type MetadataFetchFingerprint struct {
	Hash      string `json:"hash"`
	Algorithm string `json:"algorithm"`
}

// MetadataProviderCall is one fetch plus the host-only binding. Credential is
// resolved by Core, bound to the reserved handles for this invocation, and
// never serialized to the plugin. ApprovedHosts are the provider hosts an
// administrator approved; they reach the broker only for a plugin that
// declares providerEndpointHosts. MaxRequests and MaxResponseBytes narrow the
// manifest's outbound budget and per-response size; zero keeps the manifest
// limit.
type MetadataProviderCall struct {
	Request          MetadataFetchRequest
	Credential       string
	ApprovedHosts    MetadataApprovedHosts
	MaxRequests      int
	MaxResponseBytes int64
	// MaxResultBytes bounds the plugin's result envelope; zero keeps the
	// manifest limit.
	MaxResultBytes int64
	// LocalNetwork is the administrator's confirmation that the base URL
	// may be on the local network.
	LocalNetwork bool
}

// MetadataApprovedHosts are the hosts an administrator approved for one
// provider: the host of its endpoint, which may receive the credential, and
// its image hosts, which never do. Empty means nothing is approved.
type MetadataApprovedHosts struct {
	Endpoint string
	Images   []string
}

// MetadataCandidate names one review candidate the plugin returned earlier.
type MetadataCandidate struct {
	Kind       string `json:"kind"`
	ExternalID string `json:"externalId"`
}

// MetadataCandidateImagesCall asks for review image URLs of one candidate
// over metadata-provider.v2. The host-only fields are as for a fetch.
type MetadataCandidateImagesCall struct {
	Provider         MetadataFetchProvider
	Candidate        MetadataCandidate
	Credential       string
	ApprovedHosts    MetadataApprovedHosts
	MaxRequests      int
	MaxResponseBytes int64
	MaxResultBytes   int64
	LocalNetwork     bool
}

// MetadataCandidateImage is one image URL the plugin resolved, in preference
// order. Width and Height are zero when unknown. Core downloads the image
// itself, only from the provider's approved image hosts.
type MetadataCandidateImage struct {
	URL    string `json:"url"`
	Width  int    `json:"width,omitempty"`
	Height int    `json:"height,omitempty"`
}

// MetadataCandidateImagesResult is a validated candidate_images envelope.
type MetadataCandidateImagesResult struct {
	Plugin   MetadataProviderPlugin
	Outcome  string
	Images   []MetadataCandidateImage
	Failure  *MetadataFetchFailure
	Requests int
	Throttle MetadataProviderThrottle
}

// MetadataFetchClaim is one raw provider claim. Core stamps the observation
// time because the WASI guest has no trusted clock.
type MetadataFetchClaim struct {
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	Evidence   json.RawMessage `json:"evidence"`
	Confidence float64         `json:"confidence"`
	Authority  int64           `json:"authority"`
}

// MetadataFetchCandidate is one provider result Core records for review.
type MetadataFetchCandidate struct {
	ExternalID  string          `json:"externalId"`
	DisplayName string          `json:"displayName"`
	Evidence    json.RawMessage `json:"evidence"`
}

type MetadataFetchFailure struct {
	Code              string `json:"code"`
	RetryAfterSeconds int64  `json:"retryAfterSeconds,omitempty"`
}

// MetadataProviderThrottle is what the broker itself saw the provider ask
// for during one invocation: whether a provider request was a 429, and the longest
// Retry-After a 429 or 503 named, measured against Core's clock. Core holds
// the provider by it whatever the plugin reports.
type MetadataProviderThrottle struct {
	RateLimited bool
	RetryAfter  time.Duration
}

func (throttle *MetadataProviderThrottle) observe(response extensionbroker.Response) {
	throttle.RateLimited = throttle.RateLimited || response.StatusCode == http.StatusTooManyRequests
	throttle.RetryAfter = max(throttle.RetryAfter, response.RetryAfter)
}

// isOptionalMetadataPortraitRequest identifies the Boobpedia File page read
// that follows a successful profile response. Its outcome applies to that
// portrait and does not set a provider hold.
func isOptionalMetadataPortraitRequest(id string, request *BrokerRequest, prior *BrokerResult) bool {
	if id != "app.velvetproject.metadata.boobpedia" || request.RequestID != "portrait-file" || request.Method != http.MethodGet ||
		prior == nil || prior.RequestID != "profile" || prior.Error != "" || prior.StatusCode < 200 || prior.StatusCode >= 300 {
		return false
	}
	target, err := url.Parse(request.URL)
	return err == nil && (strings.HasPrefix(target.Path, "/boobs/File:") || strings.HasPrefix(target.Path, "/wiki/File:"))
}

// MetadataProviderResult is a validated envelope. Contract is the contract
// the fetch went out under; Requests counts the outbound HTTP requests the
// broker performed for this invocation.
type MetadataProviderResult struct {
	Plugin     MetadataProviderPlugin
	Contract   string
	Outcome    string
	Claims     []MetadataFetchClaim
	Candidates []MetadataFetchCandidate
	Failure    *MetadataFetchFailure
	Requests   int
	Throttle   MetadataProviderThrottle
}

// MetadataProviderPlugins lists every installed plugin that declares the
// metadata provider resource, with its readiness.
func (registry *Registry) MetadataProviderPlugins(ctx context.Context) ([]MetadataProviderPlugin, error) {
	if registry == nil {
		return nil, nil
	}
	items, err := registry.List(ctx)
	if err != nil {
		return nil, err
	}
	plugins := []MetadataProviderPlugin{}
	for _, item := range items {
		if containsString(item.Manifest.Resources, MetadataProviderResource) {
			plugins = append(plugins, metadataProviderPlugin(item))
		}
	}
	return plugins, nil
}

// MetadataProviderPlugin reports one plugin's readiness. A plugin that is not
// installed reports MetadataPluginNotInstalled rather than an error.
func (registry *Registry) MetadataProviderPlugin(ctx context.Context, id string) (MetadataProviderPlugin, error) {
	if registry == nil {
		return MetadataProviderPlugin{ID: id, State: MetadataPluginNotInstalled}, nil
	}
	items, err := registry.List(ctx)
	if err != nil {
		return MetadataProviderPlugin{}, err
	}
	index := findInstallation(items, id)
	if index < 0 {
		return MetadataProviderPlugin{ID: id, State: MetadataPluginNotInstalled}, nil
	}
	return metadataProviderPlugin(items[index]), nil
}

func metadataProviderPlugin(item Installation) MetadataProviderPlugin {
	plugin := MetadataProviderPlugin{ID: item.Manifest.ID, Name: item.Manifest.Name, Version: item.Manifest.Version}
	if item.Manifest.HTTPBroker != nil {
		plugin.AllowedHosts = append([]string(nil), item.Manifest.HTTPBroker.AllowedHosts...)
		plugin.ProviderEndpointHosts = item.Manifest.HTTPBroker.ProviderEndpointHosts
		plugin.CredentialHandles = append([]string(nil), item.Manifest.HTTPBroker.CredentialHandles...)
		plugin.CredentialPlacements = append([]CredentialPlacement(nil), item.Manifest.HTTPBroker.CredentialPlacements...)
		plugin.AdministratorBaseURL = item.Manifest.HTTPBroker.AdministratorBaseURL
		plugin.LocalNetwork = plugin.AdministratorBaseURL && item.Manifest.HTTPBroker.AdministratorBaseURLLocalNetwork
	}
	plugin.ConnectionOptions = append([]ConnectionOption(nil), item.Manifest.ConnectionOptions...)
	if item.PendingUpdate != nil && item.PendingUpdate.Manifest.HTTPBroker != nil {
		plugin.PendingCredentialHandles = append([]string(nil),
			item.PendingUpdate.Manifest.HTTPBroker.CredentialHandles...)
	}
	plugin.IdentityURLs = append([]string(nil), item.Manifest.IdentityURLs...)
	plugin.TitleLanguage = item.Manifest.TitleLanguage
	for _, contract := range metadataProviderContracts {
		if containsString(item.Manifest.ResourceContracts[MetadataProviderResource], contract) {
			plugin.Contracts = append(plugin.Contracts, contract)
		}
	}
	switch {
	case !containsString(item.Manifest.Resources, MetadataProviderResource) || len(plugin.Contracts) == 0 ||
		item.Manifest.HTTPBroker == nil:
		plugin.State = MetadataPluginIncompatible
	case item.State != StateEnabled:
		plugin.State = MetadataPluginDisabled
	case !permissionsSubset([]Permission{PermissionHTTPFetch}, item.GrantedPermissions):
		plugin.State = MetadataPluginIncompatible
	default:
		plugin.State = MetadataPluginReady
	}
	return plugin
}

// InvokeMetadataProvider sends one fetch to plugin id and validates the
// answer. It returns ErrMetadataProviderUnavailable without invoking anything
// when the plugin is not ready, and ErrMetadataProviderFailed when the plugin
// fails or answers outside the contract. A plugin-reported failure is a
// successful result with Outcome MetadataOutcomeFailed.
func (registry *Registry) InvokeMetadataProvider(ctx context.Context, id string,
	call MetadataProviderCall) (MetadataProviderResult, error) {
	if !validMetadataFetchRequest(call.Request) || !validMetadataBinding(call.Credential, call.ApprovedHosts,
		call.MaxRequests, call.MaxResponseBytes) {
		return MetadataProviderResult{}, ErrInvalid
	}
	call.Request.Provider.CredentialBound = call.Credential != ""
	invocation, err := registry.invokeMetadataOperation(ctx, id, MetadataProviderFetch, func(plugin MetadataProviderPlugin) any {
		request := call.Request
		request.Provider.CredentialKind = disclosedCredentialKind(plugin, call.Credential)
		request.Provider.Options = declaredConnectionOptions(plugin, request.Provider.Options)
		return request
	}, metadataBinding{
		credential: call.Credential, hosts: call.ApprovedHosts, maxRequests: call.MaxRequests,
		maxResponseBytes: call.MaxResponseBytes, endpoint: call.Request.Provider.Endpoint,
		maxResultBytes: call.MaxResultBytes, localNetwork: call.LocalNetwork})
	result := MetadataProviderResult{Plugin: invocation.plugin, Requests: invocation.requests, Throttle: invocation.throttle}
	if err != nil {
		return result, err
	}
	envelope, err := decodeMetadataEnvelope(invocation.contract, invocation.payload)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrMetadataProviderFailed, err)
	}
	envelope.Plugin, envelope.Contract, envelope.Requests = invocation.plugin, invocation.contract, invocation.requests
	envelope.Throttle = invocation.throttle
	return envelope, nil
}

// InvokeMetadataCandidateImages asks plugin id for review image URLs of one
// candidate over metadata-provider.v2. A ready plugin that does not declare
// v2 is reported as ErrMetadataProviderUpgradeRequired without invoking it.
// Errors and plugin-reported failures are as for InvokeMetadataProvider.
func (registry *Registry) InvokeMetadataCandidateImages(ctx context.Context, id string,
	call MetadataCandidateImagesCall) (MetadataCandidateImagesResult, error) {
	if !validMetadataProvider(call.Provider) || !metadataFieldPattern.MatchString(call.Candidate.Kind) ||
		strings.TrimSpace(call.Candidate.ExternalID) == "" || len(call.Candidate.ExternalID) > 191 ||
		!validMetadataBinding(call.Credential, call.ApprovedHosts, call.MaxRequests, call.MaxResponseBytes) {
		return MetadataCandidateImagesResult{}, ErrInvalid
	}
	call.Provider.CredentialBound = call.Credential != ""
	invocation, err := registry.invokeMetadataOperation(ctx, id, MetadataProviderCandidateImages, func(plugin MetadataProviderPlugin) any {
		provider := call.Provider
		provider.CredentialKind = disclosedCredentialKind(plugin, call.Credential)
		provider.Options = declaredConnectionOptions(plugin, provider.Options)
		return struct {
			Provider  MetadataFetchProvider `json:"provider"`
			Candidate MetadataCandidate     `json:"candidate"`
		}{Provider: provider, Candidate: call.Candidate}
	}, metadataBinding{credential: call.Credential,
		hosts: call.ApprovedHosts, maxRequests: call.MaxRequests, maxResponseBytes: call.MaxResponseBytes,
		endpoint: call.Provider.Endpoint, maxResultBytes: call.MaxResultBytes, localNetwork: call.LocalNetwork})
	result := MetadataCandidateImagesResult{Plugin: invocation.plugin, Requests: invocation.requests, Throttle: invocation.throttle}
	if err != nil {
		return result, err
	}
	envelope, err := decodeMetadataImagesEnvelope(invocation.contract, invocation.payload)
	if err != nil {
		return result, fmt.Errorf("%w: %v", ErrMetadataProviderFailed, err)
	}
	envelope.Plugin, envelope.Requests, envelope.Throttle = invocation.plugin, invocation.requests, invocation.throttle
	return envelope, nil
}

// metadataBinding is the host-only part of one invocation.
type metadataBinding struct {
	credential       string
	hosts            MetadataApprovedHosts
	maxRequests      int
	maxResponseBytes int64
	// endpoint is the provider endpoint; it binds the broker's base URL for
	// a plugin that declares administratorBaseUrl.
	endpoint string
	// maxResultBytes bounds the result envelope; zero keeps the manifest limit.
	maxResultBytes int64
	localNetwork   bool
}

// metadataInvocation is one completed plugin call before its envelope is
// decoded: the contract Core sent, the payload the plugin answered, how
// many outbound requests the broker performed, and the throttle it saw.
type metadataInvocation struct {
	plugin   MetadataProviderPlugin
	contract string
	payload  json.RawMessage
	requests int
	throttle MetadataProviderThrottle
}

// invokeMetadataOperation sends one operation, under the oldest contract the
// plugin declares that carries it, with the credential and approved provider
// hosts bound for this invocation only. body builds the operation's request
// for the ready plugin. Every outcome is audited.
func (registry *Registry) invokeMetadataOperation(ctx context.Context, id, operation string,
	body func(MetadataProviderPlugin) any, binding metadataBinding) (metadataInvocation, error) {
	if registry == nil {
		return metadataInvocation{}, ErrMetadataProviderUnavailable
	}
	plugin, err := registry.MetadataProviderPlugin(ctx, id)
	if err != nil {
		return metadataInvocation{}, fmt.Errorf("%w: %v", ErrMetadataProviderUnavailable, err)
	}
	invocation := metadataInvocation{plugin: plugin}
	if plugin.State != MetadataPluginReady {
		return invocation, fmt.Errorf("%w: %s", ErrMetadataProviderUnavailable, plugin.State)
	}
	for _, contract := range metadataProviderContracts[metadataOperationSince[operation]:] {
		if containsString(plugin.Contracts, contract) {
			invocation.contract = contract
			break
		}
	}
	if invocation.contract == "" {
		return invocation, ErrMetadataProviderUpgradeRequired
	}
	if needsUpdateApproval(plugin, binding.credential) {
		return invocation, ErrMetadataProviderUpdateApprovalRequired
	}
	credential, err := registry.runtimeCredential(ctx, id)
	if err != nil {
		return invocation, fmt.Errorf("%w: %v", ErrMetadataProviderUnavailable, err)
	}
	encoded, err := json.Marshal(body(plugin))
	if err != nil {
		return invocation, ErrInvalid
	}
	// The request body's fields follow the contract and operation; marshal
	// them into one object without allowing the body to override either.
	fields := map[string]json.RawMessage{}
	if err := json.Unmarshal(encoded, &fields); err != nil {
		return invocation, ErrInvalid
	}
	fields["contract"], _ = json.Marshal(invocation.contract)
	fields["operation"], _ = json.Marshal(operation)
	payload, err := json.Marshal(fields)
	if err != nil {
		return invocation, ErrInvalid
	}
	options := &invocationOptions{maxRequests: binding.maxRequests, maxResponseBytes: binding.maxResponseBytes,
		providerHosts: binding.hosts.brokerHosts()}
	if plugin.AdministratorBaseURL {
		options.providerBaseURL = binding.endpoint
		options.providerBaseURLLocal = plugin.LocalNetwork && binding.localNetwork
	}
	if binding.credential != "" {
		options.credentials = metadataCredentialStore{extensionID: id, value: binding.credential,
			placements: plugin.CredentialPlacements}
	}
	requestID := metadataRequestID()
	response, err := registry.invokeMetadataPlugin(ctx, id, credential, requestID, payload, options)
	outcome := "completed"
	switch {
	case err != nil && ctx.Err() != nil:
		outcome = "cancelled"
	case err != nil:
		outcome = "failed"
	case !response.OK:
		outcome = "rejected"
	}
	registry.auditMetadataInvocation(ctx, id, requestID, operation, outcome)
	invocation.requests, invocation.throttle = options.httpRequests, options.throttle
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return invocation, ctxErr
		}
		return invocation, fmt.Errorf("%w: %v", ErrMetadataProviderFailed, err)
	}
	if !response.OK {
		return invocation, fmt.Errorf("%w: the plugin rejected the request", ErrMetadataProviderFailed)
	}
	if binding.maxResultBytes > 0 && int64(len(response.Payload)) > binding.maxResultBytes {
		return invocation, fmt.Errorf("%w: the result exceeds the provider's limit", ErrMetadataProviderFailed)
	}
	invocation.payload = response.Payload
	return invocation, nil
}

// brokerHosts is the approved provider hosts as broker policy, each host
// once: only the endpoint host may receive the credential, including when it
// is also an image host.
func (hosts MetadataApprovedHosts) brokerHosts() []extensionbroker.ProviderHost {
	result := []extensionbroker.ProviderHost{}
	seen := map[string]struct{}{}
	add := func(host string, credentials bool) {
		key := strings.ToLower(strings.TrimSpace(host))
		if _, duplicate := seen[key]; duplicate || key == "" {
			return
		}
		seen[key] = struct{}{}
		result = append(result, extensionbroker.ProviderHost{Host: host, Credentials: credentials})
	}
	add(hosts.Endpoint, true)
	for _, host := range hosts.Images {
		add(host, false)
	}
	return result
}

func (registry *Registry) invokeMetadataPlugin(ctx context.Context, id, credential, requestID string,
	payload json.RawMessage, options *invocationOptions) (Response, error) {
	runner := NewRunner(registry)
	for {
		response, err := runner.Invoke(ctx, id, credential, PermissionHTTPFetch, Request{
			Version: ContractVersion, RequestID: requestID, Kind: "resource", Name: MetadataProviderResource,
			Method: http.MethodPost, Payload: payload, options: options,
		})
		// A full concurrency slot is back-pressure, not failure.
		if !errors.Is(err, ErrConflict) {
			return response, err
		}
		select {
		case <-ctx.Done():
			return Response{}, ctx.Err()
		case <-time.After(20 * time.Millisecond):
		}
	}
}

// auditMetadataInvocation records the extension, outcome, and request ID only;
// never the entity, provider configuration, or credential.
func (registry *Registry) auditMetadataInvocation(ctx context.Context, id, requestID, operation, outcome string) {
	registry.hostMu.RLock()
	audit := registry.capabilityAudit
	registry.hostMu.RUnlock()
	if audit == nil {
		return
	}
	if err := audit.RecordExtensionBrokerAudit(context.WithoutCancel(ctx), extensionbroker.AuditEvent{
		ContractVersion: extensionbroker.ContractVersion, ExtensionID: id, RequestID: requestID,
		Method: operation, Host: MetadataProviderResource, Outcome: outcome, OccurredAt: time.Now().UTC(),
	}); err != nil {
		slog.Warn("metadata provider audit failed", "request_id", requestID, "outcome", outcome, "error", err)
	}
}

// validMetadataBinding bounds the credential, budgets, and approved hosts of
// one invocation. Host syntax is checked again by the broker.
func validMetadataBinding(credential string, hosts MetadataApprovedHosts, maxRequests int, maxResponseBytes int64) bool {
	if len(credential) > 8192 || strings.ContainsAny(credential, "\x00\r\n") || maxRequests < 0 || maxResponseBytes < 0 ||
		len(hosts.Endpoint) > 253 || len(hosts.Images) > maximumMetadataImageHosts {
		return false
	}
	for _, host := range hosts.Images {
		if host == "" || len(host) > 253 {
			return false
		}
	}
	return true
}

// declaredConnectionOptions keeps the enabled options the plugin declares.
func declaredConnectionOptions(plugin MetadataProviderPlugin, options map[string]bool) map[string]bool {
	var kept map[string]bool
	for _, option := range plugin.ConnectionOptions {
		if options[option.Key] {
			if kept == nil {
				kept = map[string]bool{}
			}
			kept[option.Key] = true
		}
	}
	return kept
}

func validMetadataProvider(provider MetadataFetchProvider) bool {
	if strings.TrimSpace(provider.Key) == "" || len(provider.Key) > 120 || len(provider.Name) > 240 || len(provider.Endpoint) > 2048 ||
		len(provider.AllowedFields) == 0 || len(provider.AllowedFields) > 100 || len(provider.Options) > 8 {
		return false
	}
	for _, field := range provider.AllowedFields {
		if len(field) == 0 || len(field) > 80 {
			return false
		}
	}
	return true
}

func validMetadataFetchRequest(request MetadataFetchRequest) bool {
	entity := request.Entity
	if !validMetadataProvider(request.Provider) || !metadataFieldPattern.MatchString(entity.Kind) ||
		len(entity.Name) > 500 || len(entity.ExternalID) > 512 || len(entity.StashBoxIDs) > 16 ||
		len(entity.TitleHints) > 16 || len(entity.StudioHints) > 16 || len(entity.Fingerprints) > 64 ||
		len(entity.Cursor) > 1024 || entity.DurationMS < 0 {
		return false
	}
	for _, values := range [][]string{entity.StashBoxIDs, entity.TitleHints, entity.StudioHints} {
		for _, value := range values {
			if value == "" || len(value) > 500 {
				return false
			}
		}
	}
	for _, group := range entity.Fingerprints {
		if len(group) == 0 || len(group) > 8 {
			return false
		}
		for _, fingerprint := range group {
			if fingerprint.Hash == "" || len(fingerprint.Hash) > 128 || fingerprint.Algorithm == "" || len(fingerprint.Algorithm) > 40 {
				return false
			}
		}
	}
	return true
}

// decodeMetadataEnvelope strictly decodes the plugin answer: the contract
// Core sent is echoed, unknown fields and trailing data are refused, and every
// list, value, and evidence document is bounded.
func decodeMetadataEnvelope(contract string, payload json.RawMessage) (MetadataProviderResult, error) {
	var envelope struct {
		Contract   string                   `json:"contract"`
		Outcome    string                   `json:"outcome"`
		Claims     []MetadataFetchClaim     `json:"claims"`
		Candidates []MetadataFetchCandidate `json:"candidates"`
		Failure    *MetadataFetchFailure    `json:"failure"`
	}
	if err := decodeStrictMetadataEnvelope(payload, &envelope); err != nil {
		return MetadataProviderResult{}, err
	}
	if envelope.Contract != contract {
		return MetadataProviderResult{}, errors.New("metadata envelope is outside the contract")
	}
	result := MetadataProviderResult{Outcome: envelope.Outcome}
	switch envelope.Outcome {
	case MetadataOutcomeMatched:
		if len(envelope.Claims) == 0 || len(envelope.Claims) > maximumMetadataClaims || envelope.Candidates != nil ||
			envelope.Failure != nil {
			return MetadataProviderResult{}, errors.New("matched envelope is invalid")
		}
		for _, claim := range envelope.Claims {
			if !metadataFieldPattern.MatchString(claim.Field) || len(claim.Value) == 0 ||
				len(claim.Value) > maximumMetadataClaimBytes || !json.Valid(claim.Value) ||
				!jsonObject(claim.Evidence, maximumMetadataEvidenceBytes) || math.IsNaN(claim.Confidence) ||
				claim.Confidence < 0 || claim.Confidence > 1 || claim.Authority < 0 || claim.Authority > 100 {
				return MetadataProviderResult{}, errors.New("metadata claim is invalid")
			}
		}
		result.Claims = envelope.Claims
	case MetadataOutcomeCandidates:
		if len(envelope.Candidates) == 0 || len(envelope.Candidates) > maximumMetadataCandidates || envelope.Claims != nil ||
			envelope.Failure != nil {
			return MetadataProviderResult{}, errors.New("candidates envelope is invalid")
		}
		seen := make(map[string]struct{}, len(envelope.Candidates))
		for _, candidate := range envelope.Candidates {
			if strings.TrimSpace(candidate.ExternalID) == "" || len(candidate.ExternalID) > 191 ||
				len(candidate.DisplayName) > 500 || !jsonObject(candidate.Evidence, maximumMetadataEvidenceBytes) {
				return MetadataProviderResult{}, errors.New("metadata candidate is invalid")
			}
			if _, duplicate := seen[candidate.ExternalID]; duplicate {
				return MetadataProviderResult{}, errors.New("metadata candidate is duplicated")
			}
			seen[candidate.ExternalID] = struct{}{}
		}
		result.Candidates = envelope.Candidates
	case MetadataOutcomeNoMatch:
		if envelope.Claims != nil || envelope.Candidates != nil || envelope.Failure != nil {
			return MetadataProviderResult{}, errors.New("no-match envelope is invalid")
		}
	case MetadataOutcomeFailed:
		if envelope.Claims != nil || envelope.Candidates != nil {
			return MetadataProviderResult{}, errors.New("failed envelope is invalid")
		}
		if err := validMetadataFailure(envelope.Failure); err != nil {
			return MetadataProviderResult{}, err
		}
		result.Failure = envelope.Failure
	default:
		return MetadataProviderResult{}, errors.New("metadata outcome is unknown")
	}
	return result, nil
}

// decodeMetadataImagesEnvelope strictly decodes a candidate_images answer:
// the contract is echoed and every image is a bounded HTTPS URL with
// non-negative dimensions.
func decodeMetadataImagesEnvelope(contract string, payload json.RawMessage) (MetadataCandidateImagesResult, error) {
	var envelope struct {
		Contract string                   `json:"contract"`
		Outcome  string                   `json:"outcome"`
		Images   []MetadataCandidateImage `json:"images"`
		Failure  *MetadataFetchFailure    `json:"failure"`
	}
	if err := decodeStrictMetadataEnvelope(payload, &envelope); err != nil {
		return MetadataCandidateImagesResult{}, err
	}
	if envelope.Contract != contract {
		return MetadataCandidateImagesResult{}, errors.New("metadata envelope is outside the contract")
	}
	result := MetadataCandidateImagesResult{Outcome: envelope.Outcome}
	switch envelope.Outcome {
	case MetadataOutcomeMatched:
		if len(envelope.Images) == 0 || len(envelope.Images) > maximumMetadataImages || envelope.Failure != nil {
			return MetadataCandidateImagesResult{}, errors.New("images envelope is invalid")
		}
		for _, image := range envelope.Images {
			target, err := url.Parse(image.URL)
			if err != nil || len(image.URL) > maximumMetadataImageURLBytes || target.Scheme != "https" || target.Host == "" ||
				target.User != nil || target.Fragment != "" || image.Width < 0 || image.Width > maximumMetadataImageSide ||
				image.Height < 0 || image.Height > maximumMetadataImageSide {
				return MetadataCandidateImagesResult{}, errors.New("metadata image is invalid")
			}
		}
		result.Images = envelope.Images
	case MetadataOutcomeNoMatch:
		if envelope.Images != nil || envelope.Failure != nil {
			return MetadataCandidateImagesResult{}, errors.New("no-match envelope is invalid")
		}
	case MetadataOutcomeFailed:
		if envelope.Images != nil {
			return MetadataCandidateImagesResult{}, errors.New("failed envelope is invalid")
		}
		if err := validMetadataFailure(envelope.Failure); err != nil {
			return MetadataCandidateImagesResult{}, err
		}
		result.Failure = envelope.Failure
	default:
		return MetadataCandidateImagesResult{}, errors.New("metadata outcome is unknown")
	}
	return result, nil
}

// decodeStrictMetadataEnvelope decodes one bounded envelope, refusing unknown
// fields and trailing data.
func decodeStrictMetadataEnvelope(payload json.RawMessage, envelope any) error {
	if len(payload) == 0 || len(payload) > maximumMetadataEnvelopeBytes {
		return errors.New("metadata envelope is empty or too large")
	}
	decoder := json.NewDecoder(bytes.NewReader(payload))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(envelope); err != nil {
		return errors.New("metadata envelope is malformed")
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return errors.New("metadata envelope has trailing data")
	}
	return nil
}

func validMetadataFailure(failure *MetadataFetchFailure) error {
	if failure == nil || failure.RetryAfterSeconds < 0 ||
		failure.RetryAfterSeconds > int64(extensionbroker.MaximumRetryAfter/time.Second) {
		return errors.New("failed envelope is invalid")
	}
	if _, known := metadataFailureCodes[failure.Code]; !known {
		return errors.New("metadata failure code is unknown")
	}
	return nil
}

func jsonObject(value json.RawMessage, limit int) bool {
	trimmed := bytes.TrimSpace(value)
	return len(trimmed) >= 2 && len(trimmed) <= limit && trimmed[0] == '{' && json.Valid(trimmed)
}

// metadataCredentialStore binds one Core-held credential to the reserved
// handles and the manifest's placements of one extension for one invocation.
type metadataCredentialStore struct {
	extensionID string
	value       string
	placements  []CredentialPlacement
}

// reservedMetadataCredentialHandle reports a handle whose placement Core
// fixes, which a manifest cannot redeclare.
func reservedMetadataCredentialHandle(handle string) bool {
	switch handle {
	case MetadataCredentialBearer, MetadataCredentialAPIKey, MetadataCredentialQueryAPIKey:
		return true
	}
	return false
}

func (store metadataCredentialStore) ResolveExtensionCredential(ctx context.Context, extensionID, handle string) (extensionbroker.Credential, error) {
	if err := ctx.Err(); err != nil {
		return extensionbroker.Credential{}, err
	}
	if extensionID != store.extensionID || store.value == "" {
		return extensionbroker.Credential{}, extensionbroker.ErrCredentialUnavailable
	}
	switch handle {
	case MetadataCredentialBearer:
		return extensionbroker.Credential{HeaderName: "Authorization", HeaderValue: "Bearer " + store.value}, nil
	case MetadataCredentialAPIKey:
		return extensionbroker.Credential{HeaderName: "ApiKey", HeaderValue: store.value}, nil
	case MetadataCredentialQueryAPIKey:
		if MetadataCredentialKind(store.value) != MetadataCredentialKindAPIKey {
			return extensionbroker.Credential{}, extensionbroker.ErrCredentialUnavailable
		}
		return extensionbroker.Credential{QueryName: "api_key", QueryValue: store.value}, nil
	}
	for _, placement := range store.placements {
		if placement.Handle != handle {
			continue
		}
		if placement.Query != "" {
			return extensionbroker.Credential{QueryName: placement.Query, QueryValue: store.value}, nil
		}
		return extensionbroker.Credential{HeaderName: placement.Header, HeaderValue: placement.Prefix + store.value}, nil
	}
	return extensionbroker.Credential{}, extensionbroker.ErrCredentialUnavailable
}

func metadataRequestID() string {
	var random [12]byte
	_, _ = rand.Read(random[:])
	return "metadata-" + hex.EncodeToString(random[:])
}
