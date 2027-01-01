package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/pluginsources"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// ErrPluginUnavailable means a plugin-backed provider's plugin is not
// installed, not enabled, or does not serve metadata-provider.v1. The run
// fails with code plugin_unavailable; Core never falls back to a built-in
// adapter.
var ErrPluginUnavailable = errors.New("metadata provider plugin is unavailable")

// ErrPluginUpgradeRequired means the provider's plugin is ready but does not
// serve the contract an operation needs (review images need
// metadata-provider.v2). It is a kind of ErrPluginUnavailable.
var ErrPluginUpgradeRequired = fmt.Errorf("%w: the plugin must be upgraded", ErrPluginUnavailable)

// ErrPluginUpdateApprovalRequired means the provider's credential is an API Key
// only the plugin's update staged for review can send. Runs fail
// with code plugin_update_required, which tells the administrator to approve
// the update in Plugins. It is a kind of ErrPluginUnavailable.
var ErrPluginUpdateApprovalRequired = fmt.Errorf("%w: approve the plugin's update", ErrPluginUnavailable)

// PluginProviders is Core's port to metadata provider plugins. The extension
// registry implements it.
type PluginProviders interface {
	MetadataProviderPlugin(context.Context, string) (extensions.MetadataProviderPlugin, error)
	InvokeMetadataProvider(context.Context, string, extensions.MetadataProviderCall) (extensions.MetadataProviderResult, error)
	InvokeMetadataCandidateImages(context.Context, string, extensions.MetadataCandidateImagesCall) (extensions.MetadataCandidateImagesResult, error)
}

// pluginRunTimeout bounds a plugin-backed run before claims are stored. The
// plugin's reviewed manifest timeout and per-request broker timeouts are the
// tighter bounds; provider.Timeout governs only built-in single requests.
var pluginRunTimeout = 5 * time.Minute

// maximumPluginFingerprintGroups is the metadata-provider contract's bound on
// fingerprint groups in one fetch.
const maximumPluginFingerprintGroups = 64

// claim fields whose value names the provider namespace Core owns.
var namespacedPluginFields = map[string]struct{}{"external_alias": {}, "marker_set": {}}

// fetchFromPlugin asks the provider's plugin to fetch for one entity and
// returns permitted provider claims. Candidates are recorded for review and
// never applied; every returned error has already been recorded as a failed
// run. The run's eligibility step (checkInvocable) has already confirmed
// the plugin runtime and the provider's content eligibility.
func (service *Service) fetchFromPlugin(ctx, runContext context.Context, provider storage.MetadataProvider,
	entityID, actor string, requestBody providerRequest, secret string) ([]storage.ProviderMetadataClaim, int, error) {
	if until := service.heldUntil(ctx, provider, time.Now()); !until.IsZero() {
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "rate_limited",
			&RunFailure{Code: "rate_limited", Cause: ErrProviderFailed, RetryAt: until})
	}
	// Older TMDB bundles understand movies only. Keep movie lookups working
	// and report the required update before submitting a person to the plugin.
	if provider.IsTMDBPerson(requestBody.Entity.Kind) {
		status, err := service.plugins.MetadataProviderPlugin(runContext, provider.PluginID)
		if err != nil {
			return nil, 0, service.failRun(ctx, provider, entityID, actor, "plugin_unavailable", errors.Join(ErrPluginUnavailable, err))
		}
		if status.State == extensions.MetadataPluginReady && !supportsTMDBPeople(status.Version) {
			return nil, 0, service.failRun(ctx, provider, entityID, actor, "plugin_upgrade_required", ErrPluginUpgradeRequired)
		}
	}
	result, err := service.plugins.InvokeMetadataProvider(runContext, provider.PluginID, extensions.MetadataProviderCall{
		Request: pluginFetchRequest(provider, requestBody), Credential: secret, ApprovedHosts: approvedPluginHosts(provider),
		MaxRequests: provider.RequestBudget, MaxResultBytes: provider.MaxResultBytes,
		LocalNetwork: provider.Connection.LocalNetwork(),
	})
	service.holdForThrottle(ctx, provider, result.Throttle, time.Now().UTC())
	switch {
	case errors.Is(err, extensions.ErrMetadataProviderUpdateApprovalRequired):
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "plugin_update_required",
			errors.Join(ErrPluginUpdateApprovalRequired, err))
	case errors.Is(err, extensions.ErrMetadataProviderUnavailable):
		return nil, 0, service.failRun(ctx, provider, entityID, actor, "plugin_unavailable", errors.Join(ErrPluginUnavailable, err))
	case err != nil && runContext.Err() != nil:
		code := "provider_failed"
		if errors.Is(runContext.Err(), context.DeadlineExceeded) {
			code = "timeout"
		}
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, code, errors.Join(ErrProviderFailed, err))
	case err != nil:
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, "plugin_failed", errors.Join(ErrProviderFailed, err))
	}
	now := time.Now().UTC()
	switch result.Outcome {
	case extensions.MetadataOutcomeNoMatch:
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, "no_match", ErrAmbiguousMatch)
	case extensions.MetadataOutcomeCandidates:
		candidates := make([]storage.MetadataMatchCandidateInput, 0, len(result.Candidates))
		for _, candidate := range result.Candidates {
			candidates = append(candidates, storage.MetadataMatchCandidateInput{ExternalID: candidate.ExternalID,
				DisplayName: candidate.DisplayName, EvidenceJSON: pluginEvidence(result.Plugin, result.Contract, candidate.Evidence),
				Unavailable: pluginCandidateUnavailable(requestBody.Entity.Kind, candidate.Evidence)})
		}
		// The candidates outlive a run canceled after the plugin answered.
		recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
		stop := service.review.await(recordCtx, reviewRun{provider: provider, entityID: entityID,
			entity: requestBody.Entity}, candidates)
		cancel()
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, stop.Code, stop.Cause)
	case extensions.MetadataOutcomeFailed:
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, result.Failure.Code,
			service.pluginFailure(ctx, provider, result.Failure, now))
	}
	claims := make([]storage.ProviderMetadataClaim, 0, len(result.Claims))
	for _, value := range result.Claims {
		if !pluginClaimNamespaceOwned(provider.IdentityNamespace(requestBody.Entity.Kind), value) {
			return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, "invalid_result", ErrInvalidResult)
		}
		claims = append(claims, storage.ProviderMetadataClaim{Field: value.Field, ValueJSON: value.Value,
			EvidenceJSON: pluginEvidence(result.Plugin, result.Contract, value.Evidence), Confidence: value.Confidence,
			Authority: value.Authority, ObservedAt: now, TitleLanguage: result.Plugin.TitleLanguage})
	}
	claims = permittedClaims(provider.AllowedFields, claims)
	if provider.IsTMDBPerson(requestBody.Entity.Kind) && (requestBody.Entity.ProviderID == "" || externalAliasID(claims) != requestBody.Entity.ProviderID) {
		return nil, result.Requests, service.failRun(ctx, provider, entityID, actor, "invalid_result", ErrInvalidResult)
	}
	return claims, result.Requests, nil
}

// approvedPluginHosts are the provider hosts an administrator approved; the
// extension host binds them only for a plugin that declares
// providerEndpointHosts.
func approvedPluginHosts(provider storage.MetadataProvider) extensions.MetadataApprovedHosts {
	endpoint, images := provider.ApprovedProviderHosts()
	return extensions.MetadataApprovedHosts{Endpoint: endpoint, Images: images}
}

// pluginFetchProvider is the provider configuration every operation discloses.
func pluginFetchProvider(provider storage.MetadataProvider) extensions.MetadataFetchProvider {
	fetch := extensions.MetadataFetchProvider{Key: provider.Key, Name: provider.Name, Endpoint: pluginAPIEndpoint(provider.PluginID, provider.Endpoint),
		AllowedFields: append([]string(nil), provider.AllowedFields...), IncludeDrafts: provider.IncludeDrafts}
	for _, option := range provider.Connection.Options {
		if fetch.Options == nil {
			fetch.Options = map[string]bool{}
		}
		fetch.Options[option] = true
	}
	return fetch
}

// pluginFetchRequest discloses only the bounded, path-free entity description
// Core sends built-in adapters, minus Core identifiers.
func pluginFetchRequest(provider storage.MetadataProvider, requestBody providerRequest) extensions.MetadataFetchRequest {
	entity := requestBody.Entity
	fingerprints := make([][]extensions.MetadataFetchFingerprint, 0, len(entity.Fingerprints))
	for _, group := range entity.Fingerprints {
		values := make([]extensions.MetadataFetchFingerprint, 0, len(group))
		for _, fingerprint := range group {
			values = append(values, extensions.MetadataFetchFingerprint{Hash: fingerprint.Hash, Algorithm: fingerprint.Algorithm})
		}
		fingerprints = append(fingerprints, values)
	}
	if len(fingerprints) == 0 {
		fingerprints = nil
	}
	return extensions.MetadataFetchRequest{
		Provider: pluginFetchProvider(provider),
		Entity: extensions.MetadataFetchEntity{Kind: entity.Kind, Name: entity.Name, ExternalID: entity.ProviderID,
			StashBoxIDs: entity.StashIDs, DurationMS: entity.DurationMS, TitleHints: entity.TitleHints,
			StudioHints: entity.StudioHints, Fingerprints: fingerprints, Cursor: entity.Cursor},
		HoldForReview: entity.HoldForReview,
	}
}

// holdForThrottle holds the provider for what the broker itself saw during
// the invocation, whatever the plugin went on to report: the longest
// Retry-After a 429 or 503 named, or a minute for a 429 that named none, as
// the retired built-in adapters did. It never shortens a hold.
func (service *Service) holdForThrottle(ctx context.Context, provider storage.MetadataProvider,
	throttle extensions.MetadataProviderThrottle, now time.Time) {
	switch {
	case throttle.RetryAfter > 0:
		service.holdProvider(ctx, provider, now.Add(throttle.RetryAfter), holdReason(true))
	case throttle.RateLimited:
		service.holdProvider(ctx, provider, now.Add(time.Minute), holdReason(false))
	}
}

// pluginFailure maps a plugin-reported failure onto Core's run failure and
// honors a rate limit with the same Provider Hold built-ins use. Any failure
// reports the hold in force, as built-in requests did.
func (service *Service) pluginFailure(ctx context.Context, provider storage.MetadataProvider, failure *extensions.MetadataFetchFailure,
	now time.Time) error {
	cause := ErrProviderFailed
	switch failure.Code {
	case "invalid_result":
		cause = ErrInvalidResult
	case "result_too_large":
		cause = ErrResultTooLarge
	case "unsupported_definition":
		cause = ErrUnsupportedDefinition
	}
	runFailure := &RunFailure{Code: failure.Code, Cause: cause}
	until := time.Time{}
	if failure.Code == "rate_limited" {
		until = now.Add(time.Minute)
	}
	if failure.RetryAfterSeconds > 0 {
		until = now.Add(time.Duration(failure.RetryAfterSeconds) * time.Second)
	}
	if held := service.holdProvider(ctx, provider, until, holdReason(failure.RetryAfterSeconds > 0)); held.After(now) {
		runFailure.RetryAt = held
	}
	return runFailure
}

// pluginCandidateUnavailable reads the provider's own deletion state from a
// candidate's evidence, as the retired built-in stash-box adapter did: a
// deleted candidate is unavailable, except a deleted performer merged into
// another.
func pluginCandidateUnavailable(kind string, evidence json.RawMessage) bool {
	var state struct {
		Deleted      bool   `json:"deleted"`
		MergedIntoID string `json:"mergedIntoId"`
	}
	if json.Unmarshal(evidence, &state) != nil || !state.Deleted {
		return false
	}
	return kind != string(storage.CatalogEntityPerformer) || state.MergedIntoID == ""
}

// pluginClaimNamespaceOwned requires aliases and marker sets to use the
// provider's Core-owned namespace, so a plugin cannot write identities into
// another provider's namespace.
func pluginClaimNamespaceOwned(namespace string, claim extensions.MetadataFetchClaim) bool {
	if _, namespaced := namespacedPluginFields[claim.Field]; !namespaced {
		return true
	}
	var value struct {
		Namespace string `json:"namespace"`
	}
	return json.Unmarshal(claim.Value, &value) == nil && value.Namespace == namespace
}

// pluginEvidence records which plugin build, under which contract, produced
// a claim and keeps the plugin's own evidence unchanged beside it.
func pluginEvidence(plugin extensions.MetadataProviderPlugin, contract string, evidence json.RawMessage) json.RawMessage {
	if contract == "" {
		contract = extensions.MetadataProviderContract
	}
	return mustJSON(map[string]any{
		"plugin":         map[string]string{"id": plugin.ID, "version": plugin.Version, "contract": contract},
		"sourceEvidence": evidence,
	})
}

// pluginCandidateImageURL returns the first review image URL on an approved
// image host for a candidate of a plugin-backed provider: from the stored
// candidate evidence when it carries one, otherwise from the plugin over
// metadata-provider.v2. Stored images sit at the top level for candidates
// Core built itself (and those a built-in adapter stored before the
// migration) and under sourceEvidence for candidates the plugin returned.
func (service *Service) pluginCandidateImageURL(ctx context.Context, provider storage.MetadataProvider,
	candidate storage.MetadataMatchCandidate) (string, error) {
	var evidence struct {
		Images         []candidateImage `json:"images"`
		SourceEvidence struct {
			Images []candidateImage `json:"images"`
		} `json:"sourceEvidence"`
	}
	if json.Unmarshal(candidate.EvidenceJSON, &evidence) == nil {
		for _, image := range append(evidence.Images, evidence.SourceEvidence.Images...) {
			if providerImageURLAllowed(provider, image.URL) {
				return image.URL, nil
			}
		}
	}
	if service.plugins == nil {
		return "", ErrPluginUnavailable
	}
	secret := ""
	if provider.SecretReference != "" && service.secrets != nil {
		resolved, err := service.resolveProviderSecret(ctx, provider)
		if err != nil {
			return "", ErrProviderFailed
		}
		secret = resolved
	}
	if until := service.heldUntil(ctx, provider, time.Now()); !until.IsZero() {
		return "", &RunFailure{Code: "rate_limited", Cause: ErrProviderFailed, RetryAt: until}
	}
	result, err := service.plugins.InvokeMetadataCandidateImages(ctx, provider.PluginID, extensions.MetadataCandidateImagesCall{
		Provider: pluginFetchProvider(provider), Candidate: extensions.MetadataCandidate{Kind: candidate.EntityKind,
			ExternalID: candidate.ExternalID}, Credential: secret, ApprovedHosts: approvedPluginHosts(provider),
		MaxRequests: provider.RequestBudget, MaxResultBytes: provider.MaxResultBytes,
		LocalNetwork: provider.Connection.LocalNetwork()})
	service.holdForThrottle(ctx, provider, result.Throttle, time.Now().UTC())
	switch {
	case errors.Is(err, extensions.ErrMetadataProviderUpgradeRequired):
		return "", errors.Join(ErrPluginUpgradeRequired, err)
	case errors.Is(err, extensions.ErrMetadataProviderUpdateApprovalRequired):
		return "", errors.Join(ErrPluginUpdateApprovalRequired, err)
	case errors.Is(err, extensions.ErrMetadataProviderUnavailable):
		return "", errors.Join(ErrPluginUnavailable, err)
	case err != nil:
		return "", errors.Join(ErrProviderFailed, err)
	case result.Outcome == extensions.MetadataOutcomeFailed:
		return "", service.pluginFailure(ctx, provider, result.Failure, time.Now().UTC())
	case result.Outcome != extensions.MetadataOutcomeMatched || len(result.Images) == 0:
		return "", ErrInvalidResult
	}
	for _, image := range result.Images {
		if providerImageURLAllowed(provider, image.URL) {
			return image.URL, nil
		}
	}
	return "", fmt.Errorf("%w: no candidate image is on an approved image host", ErrOutboundDisabled)
}

func supportsTMDBPeople(version string) bool {
	order, valid := pluginsources.CompareVersions(version, "0.1.7")
	return valid && order >= 0
}

// ProviderPluginReady checks the operation before the scheduler spends a
// one-shot search. A movie-only TMDB plugin can still serve film lookups.
func (service *Service) ProviderPluginReady(ctx context.Context, providerID, entityKind string) (bool, error) {
	provider, err := service.repository.GetMetadataProvider(ctx, providerID)
	if err != nil {
		return false, err
	}
	status, err := pluginStatus(ctx, service.plugins, provider)
	if err != nil {
		return false, err
	}
	if status == nil {
		return true, nil
	}
	return status.State == extensions.MetadataPluginReady &&
		(!provider.IsTMDBPerson(entityKind) || supportsTMDBPeople(status.Version)), nil
}

// pluginStatus reports a plugin-backed provider's readiness for the
// administrator; built-in providers report nothing.
func pluginStatus(ctx context.Context, plugins PluginProviders, provider storage.MetadataProvider) (*extensions.MetadataProviderPlugin, error) {
	if provider.Adapter != storage.MetadataProviderAdapterPlugin {
		return nil, nil
	}
	if plugins == nil {
		return &extensions.MetadataProviderPlugin{ID: provider.PluginID, State: extensions.MetadataPluginNotInstalled}, nil
	}
	status, err := plugins.MetadataProviderPlugin(ctx, provider.PluginID)
	if err != nil {
		return nil, err
	}
	return &status, nil
}
