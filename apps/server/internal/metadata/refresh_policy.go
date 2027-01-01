package metadata

import (
	"errors"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// RefreshPurpose is why a provider run was queued. A scheduled refresh has
// one; a run a person or another job asked for has none.
type RefreshPurpose string

const (
	RefreshOnDemand     RefreshPurpose = ""
	RefreshRecurring    RefreshPurpose = "recurring"
	RefreshDiscovery    RefreshPurpose = "discovery"
	RefreshInterest     RefreshPurpose = "interest"
	RefreshPersonSearch RefreshPurpose = "person_search"
)

// The audit actors scheduled refreshes record. Requests queued before the
// purpose was typed carry the purpose only through these.
const (
	refreshActor      = "system:metadata-refresh"
	discoveryActor    = "system:stash-migration-discovery"
	personSearchActor = "system:metadata-person-search"
)

// RefreshPurposeForTarget is the purpose a due refresh target is run for.
func RefreshPurposeForTarget(targetPurpose string) RefreshPurpose {
	switch RefreshPurpose(targetPurpose) {
	case RefreshDiscovery:
		return RefreshDiscovery
	case RefreshInterest:
		return RefreshInterest
	case RefreshPersonSearch:
		return RefreshPersonSearch
	default:
		return RefreshRecurring
	}
}

// ParseRefreshPurpose reads the purpose a queued run carries, falling back to
// the actor for runs queued before the purpose was typed.
func ParseRefreshPurpose(purpose, actor string) RefreshPurpose {
	switch parsed := RefreshPurpose(purpose); parsed {
	case RefreshRecurring, RefreshDiscovery, RefreshInterest, RefreshPersonSearch:
		return parsed
	}
	switch actor {
	case refreshActor:
		return RefreshRecurring
	case discoveryActor:
		return RefreshDiscovery
	case personSearchActor:
		return RefreshPersonSearch
	default:
		return RefreshOnDemand
	}
}

// Scheduled reports whether the run came from a refresh target.
func (purpose RefreshPurpose) Scheduled() bool { return purpose != RefreshOnDemand }

// Actor is the audit actor a scheduled run records, or "" on demand.
func (purpose RefreshPurpose) Actor() string {
	switch purpose {
	case RefreshDiscovery:
		return discoveryActor
	case RefreshPersonSearch:
		return personSearchActor
	case RefreshRecurring, RefreshInterest:
		return refreshActor
	default:
		return ""
	}
}

// ScheduledRunKey is the idempotency key of the run a due target becomes.
// Discovery keys keep sub-second precision because discovery targets are
// re-enrolled at arbitrary instants.
func (purpose RefreshPurpose) ScheduledRunKey(providerID, entityID string, dueAt time.Time) string {
	if purpose == RefreshDiscovery {
		return "stash-migration-discovery-" + providerID + "-" + entityID + "-" +
			dueAt.UTC().Format("20060102T150405.000000000")
	}
	return "metadata-refresh-" + providerID + "-" + entityID + "-" + dueAt.UTC().Format("20060102T150405")
}

// SystemActor reports whether actor names the server rather than a person.
func SystemActor(actor string) bool { return strings.HasPrefix(actor, "system:") }

// RunRequest is a provider run's options as a caller asked for them.
type RunRequest struct {
	SearchQuery, ExternalID string
	PullGalleries           bool
	// Background marks a bulk run; it cannot carry a search or external id.
	Background bool
}

var (
	ErrRunGalleryPullCombined = errors.New("gallery pulls cannot be combined with a search, an external id, or background mode")
	ErrRunLookupConflict      = errors.New("provide either a search query or an external id, not both, within their limits")
)

// ValidateRunRequest trims a run's options and refuses combinations no
// provider run can honor. Every caller validates through it and maps the
// error to its own.
func ValidateRunRequest(request RunRequest) (RunRequest, error) {
	request.SearchQuery = strings.TrimSpace(request.SearchQuery)
	request.ExternalID = strings.TrimSpace(request.ExternalID)
	if request.PullGalleries && (request.SearchQuery != "" || request.ExternalID != "" || request.Background) {
		return RunRequest{}, ErrRunGalleryPullCombined
	}
	if len(request.SearchQuery) > 500 || len(request.ExternalID) > 512 ||
		(request.Background && (request.SearchQuery != "" || request.ExternalID != "")) ||
		(request.SearchQuery != "" && request.ExternalID != "") {
		return RunRequest{}, ErrRunLookupConflict
	}
	return request, nil
}

// RunClassification is what a failed provider run means for its job.
type RunClassification struct {
	// Outcome names an expected business outcome, such as no_match. The job
	// succeeds with it, and Code is its diagnostic. Empty for a failure.
	Outcome string
	// Code is the failure code, or the diagnostic behind Outcome.
	Code string
	// Retryable reports that the job may run again at once.
	Retryable bool
	// Message is the user-facing failure reason.
	Message string
	// Deferral asks for a scheduled refresh to run again later. When it is
	// recorded, the job fails with its message instead of Message.
	Deferral *RefreshDeferral
	// Hold is when the provider's Provider Hold should end after a throttle,
	// for every run whether or not it is deferred; zero otherwise.
	Hold time.Time
}

// RefreshDeferral reschedules a scheduled refresh after a provider throttle.
type RefreshDeferral struct {
	// TargetPurpose is the refresh-target purpose storage accepts:
	// "recurring" or "discovery". Interest refreshes defer as recurring.
	TargetPurpose string
	DueAt         time.Time
	Message       string
}

const minimumRefreshDeferral = time.Minute

// ClassifyRunFailure classifies the error a provider run returned. It does
// not cover cancellation, which the job lifecycle handles first.
func ClassifyRunFailure(err error, purpose RefreshPurpose, now time.Time) RunClassification {
	code, coded := FailureCode(err)
	if outcome := expectedRunOutcome(code); coded && outcome != "" {
		return RunClassification{Outcome: outcome, Code: code}
	}
	if !coded {
		code = "metadata_provider_failed"
	}
	classification := RunClassification{Code: code, Retryable: runRetryable(err), Message: runFailureMessage(code)}
	if code != "rate_limited" {
		return classification
	}
	due := RetryAt(err)
	if minimum := now.Add(minimumRefreshDeferral); due.Before(minimum) {
		due = minimum
	}
	classification.Hold = due
	if purpose.Scheduled() {
		targetPurpose := string(RefreshRecurring)
		if purpose == RefreshDiscovery || purpose == RefreshPersonSearch {
			targetPurpose = string(purpose)
		}
		classification.Deferral = &RefreshDeferral{TargetPurpose: targetPurpose, DueAt: due,
			Message: "The provider rate limit was reached. An automatic retry is scheduled."}
	}
	return classification
}

func expectedRunOutcome(code string) string {
	switch code {
	case "no_match":
		return "no_match"
	case "match_review_required":
		return "review_required"
	case "claim_rejected":
		return "claims_rejected"
	case "match_rejected_by_operator":
		return "match_rejected"
	default:
		return ""
	}
}

func runRetryable(err error) bool {
	if code, _ := FailureCode(err); code == "authentication_failed" || code == "permission_denied" ||
		code == "request_invalid" || code == "rate_limited" {
		return false
	}
	for _, permanent := range []error{ErrOutboundDisabled, ErrPluginUnavailable, ErrResultTooLarge, ErrInvalidResult,
		ErrUnsupportedDefinition, ErrAmbiguousMatch, ErrContentIneligible, storage.ErrMetadataProviderInvalid,
		storage.ErrMetadataProviderNotFound, storage.ErrCatalogEntityNotFound} {
		if errors.Is(err, permanent) {
			return false
		}
	}
	return true
}

func runFailureMessage(code string) string {
	switch code {
	case "authentication_failed":
		return "The metadata provider rejected its credentials. Check the provider configuration."
	case "permission_denied":
		return "The metadata provider denied access. Check the account permissions."
	case "rate_limited":
		return "The metadata provider rate limit was reached. Try again later."
	case "upstream_unavailable":
		return "The metadata provider is temporarily unavailable."
	case "invalid_result":
		return "The metadata provider returned an invalid response."
	case "provider_failed":
		return "The metadata provider could not complete the request."
	case "timeout":
		return "The metadata provider request timed out."
	case "result_too_large":
		return "The metadata provider response was too large."
	case "provider_misconfigured", "request_invalid", "invalid_alias":
		return "The metadata provider configuration is invalid."
	case "plugin_upgrade_required":
		return "This lookup needs a newer version of the metadata plugin. Review the update in Plugins."
	case "plugin_update_required":
		return "The metadata provider's API Key needs its plugin's update. Approve the update in Plugins."
	case "plugin_unavailable":
		return "The metadata provider needs its plugin. Install and enable it in Plugins."
	case "plugin_failed":
		return "The metadata provider plugin did not return a usable result."
	default:
		return "The metadata provider refresh failed."
	}
}
