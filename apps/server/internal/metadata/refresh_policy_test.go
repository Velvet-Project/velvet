package metadata_test

import (
	"fmt"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/metadata"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// TestClassifyRunFailureTable pins the classification of every
// metadata run error class: expected outcome, immediate retry and the
// user-facing failure message.
func TestClassifyRunFailureTable(t *testing.T) {
	failure := func(code string, cause error) error { return &metadata.RunFailure{Code: code, Cause: cause} }
	cases := []struct {
		err       error
		outcome   string
		retryable bool
		code      string
		message   string
	}{
		{err: failure("no_match", metadata.ErrAmbiguousMatch), outcome: "no_match", code: "no_match"},
		{err: failure("match_review_required", metadata.ErrAmbiguousMatch), outcome: "review_required", code: "match_review_required"},
		{err: failure("claim_rejected", storage.ErrMetadataProviderInvalid), outcome: "claims_rejected", code: "claim_rejected"},
		{err: failure("match_rejected_by_operator", metadata.ErrAmbiguousMatch), outcome: "match_rejected", code: "match_rejected_by_operator"},
		{err: failure("authentication_failed", metadata.ErrProviderFailed), code: "authentication_failed",
			message: "The metadata provider rejected its credentials. Check the provider configuration."},
		{err: failure("permission_denied", metadata.ErrProviderFailed), code: "permission_denied",
			message: "The metadata provider denied access. Check the account permissions."},
		{err: failure("request_invalid", metadata.ErrProviderFailed), code: "request_invalid",
			message: "The metadata provider configuration is invalid."},
		{err: failure("rate_limited", metadata.ErrProviderFailed), code: "rate_limited",
			message: "The metadata provider rate limit was reached. Try again later."},
		{err: failure("upstream_unavailable", metadata.ErrProviderFailed), retryable: true, code: "upstream_unavailable",
			message: "The metadata provider is temporarily unavailable."},
		{err: failure("timeout", metadata.ErrProviderFailed), retryable: true, code: "timeout",
			message: "The metadata provider request timed out."},
		{err: failure("provider_failed", metadata.ErrProviderFailed), retryable: true, code: "provider_failed",
			message: "The metadata provider could not complete the request."},
		{err: failure("plugin_failed", metadata.ErrProviderFailed), retryable: true, code: "plugin_failed",
			message: "The metadata provider plugin did not return a usable result."},
		{err: failure("invalid_result", metadata.ErrInvalidResult), code: "invalid_result",
			message: "The metadata provider returned an invalid response."},
		{err: failure("result_too_large", metadata.ErrResultTooLarge), code: "result_too_large",
			message: "The metadata provider response was too large."},
		{err: failure("provider_misconfigured", metadata.ErrUnsupportedDefinition), code: "provider_misconfigured",
			message: "The metadata provider configuration is invalid."},
		{err: failure("invalid_alias", storage.ErrMetadataProviderInvalid), code: "invalid_alias",
			message: "The metadata provider configuration is invalid."},
		{err: failure("plugin_unavailable", metadata.ErrPluginUnavailable), code: "plugin_unavailable",
			message: "The metadata provider needs its plugin. Install and enable it in Plugins."},
		{err: failure("plugin_unavailable", metadata.ErrPluginUpgradeRequired), code: "plugin_unavailable",
			message: "The metadata provider needs its plugin. Install and enable it in Plugins."},
		{err: failure("unknown_code", metadata.ErrProviderFailed), retryable: true, code: "unknown_code",
			message: "The metadata provider refresh failed."},
		{err: failure(" ", metadata.ErrProviderFailed), retryable: true, code: "metadata_provider_failed",
			message: "The metadata provider refresh failed."},
		{err: metadata.ErrProviderFailed, retryable: true, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: fmt.Errorf("wrapped: %w", metadata.ErrProviderFailed), retryable: true, code: "metadata_provider_failed",
			message: "The metadata provider refresh failed."},
		{err: metadata.ErrOutboundDisabled, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrPluginUnavailable, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrResultTooLarge, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrInvalidResult, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrUnsupportedDefinition, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrAmbiguousMatch, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrContentIneligible, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: storage.ErrMetadataProviderInvalid, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: storage.ErrMetadataProviderNotFound, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: storage.ErrCatalogEntityNotFound, code: "metadata_provider_failed", message: "The metadata provider refresh failed."},
		{err: metadata.ErrMatchCandidateNotFound, retryable: true, code: "metadata_provider_failed",
			message: "The metadata provider refresh failed."},
	}
	for _, test := range cases {
		t.Run(test.err.Error()+"/"+test.code, func(t *testing.T) {
			for _, purpose := range []metadata.RefreshPurpose{metadata.RefreshOnDemand, metadata.RefreshRecurring,
				metadata.RefreshDiscovery, metadata.RefreshInterest} {
				got := metadata.ClassifyRunFailure(test.err, purpose, time.Now())
				if got.Outcome != test.outcome || got.Retryable != test.retryable || got.Code != test.code ||
					got.Message != test.message {
					t.Fatalf("%q classified as %#v, want %#v", purpose, got, test)
				}
				if got.Deferral != nil && (test.code != "rate_limited" || !purpose.Scheduled()) {
					t.Fatalf("%q deferred a %s failure", purpose, test.code)
				}
			}
		})
	}
}

func TestClassifyRunFailureDefersOnlyThrottledScheduledRefreshes(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	later := now.Add(2 * time.Hour)
	soon := now.Add(10 * time.Second)
	throttled := func(retryAt time.Time) error {
		return &metadata.RunFailure{Code: "rate_limited", Cause: metadata.ErrProviderFailed, RetryAt: retryAt}
	}
	cases := []struct {
		purpose       metadata.RefreshPurpose
		retryAt       time.Time
		targetPurpose string
		due           time.Time
	}{
		{purpose: metadata.RefreshOnDemand, retryAt: later},
		{purpose: metadata.RefreshRecurring, retryAt: later, targetPurpose: "recurring", due: later},
		{purpose: metadata.RefreshDiscovery, retryAt: later, targetPurpose: "discovery", due: later},
		{purpose: metadata.RefreshPersonSearch, retryAt: later, targetPurpose: "person_search", due: later},
		// Storage refuses an interest deferral; it re-derives interest from
		// the provider's refresh policy, so interest defers as recurring.
		{purpose: metadata.RefreshInterest, retryAt: later, targetPurpose: "recurring", due: later},
		{purpose: metadata.RefreshRecurring, retryAt: soon, targetPurpose: "recurring", due: now.Add(time.Minute)},
		{purpose: metadata.RefreshDiscovery, targetPurpose: "discovery", due: now.Add(time.Minute)},
	}
	for _, test := range cases {
		got := metadata.ClassifyRunFailure(throttled(test.retryAt), test.purpose, now)
		if got.Code != "rate_limited" || got.Retryable ||
			got.Message != "The metadata provider rate limit was reached. Try again later." {
			t.Fatalf("%q throttle classified as %#v", test.purpose, got)
		}
		if test.targetPurpose == "" {
			if got.Deferral != nil {
				t.Fatalf("%q throttle was deferred: %#v", test.purpose, got.Deferral)
			}
			continue
		}
		if got.Deferral == nil || got.Deferral.TargetPurpose != test.targetPurpose || !got.Deferral.DueAt.Equal(test.due) ||
			got.Deferral.Message != "The provider rate limit was reached. An automatic retry is scheduled." {
			t.Fatalf("%q throttle deferral = %#v, want %s at %s", test.purpose, got.Deferral, test.targetPurpose, test.due)
		}
	}
}

func TestRefreshPurposeReadsLegacyActorsAndTypedPurposes(t *testing.T) {
	cases := []struct {
		purpose, actor string
		want           metadata.RefreshPurpose
	}{
		{actor: "system:metadata-refresh", want: metadata.RefreshRecurring},
		{actor: "system:stash-migration-discovery", want: metadata.RefreshDiscovery},
		{actor: "system:metadata-discovery", want: metadata.RefreshOnDemand},
		{actor: "fingerprint-match", want: metadata.RefreshOnDemand},
		{actor: "admin", want: metadata.RefreshOnDemand},
		{purpose: "recurring", actor: "system:metadata-refresh", want: metadata.RefreshRecurring},
		{purpose: "interest", actor: "system:metadata-refresh", want: metadata.RefreshInterest},
		{purpose: "discovery", actor: "system:stash-migration-discovery", want: metadata.RefreshDiscovery},
		{purpose: "unknown", actor: "system:stash-migration-discovery", want: metadata.RefreshDiscovery},
	}
	for _, test := range cases {
		if got := metadata.ParseRefreshPurpose(test.purpose, test.actor); got != test.want {
			t.Fatalf("ParseRefreshPurpose(%q, %q) = %q, want %q", test.purpose, test.actor, got, test.want)
		}
	}
	for target, want := range map[string]metadata.RefreshPurpose{"recurring": metadata.RefreshRecurring,
		"interest": metadata.RefreshInterest, "discovery": metadata.RefreshDiscovery, "person_search": metadata.RefreshPersonSearch, "": metadata.RefreshRecurring} {
		purpose := metadata.RefreshPurposeForTarget(target)
		fallback := want
		if want == metadata.RefreshInterest {
			fallback = metadata.RefreshRecurring
		}
		if purpose != want || metadata.ParseRefreshPurpose(target, purpose.Actor()) != want || metadata.ParseRefreshPurpose("", purpose.Actor()) != fallback {
			t.Fatalf("target purpose %q = %q (actor %q)", target, purpose, purpose.Actor())
		}
	}
}

// Every throttled run holds the provider, whether or not it is deferred; the
// hold is never shorter than a minute.
func TestClassifyRunFailureHoldsTheProviderForEveryThrottledRun(t *testing.T) {
	now := time.Date(2026, 11, 6, 12, 0, 0, 0, time.UTC)
	later := now.Add(2 * time.Hour)
	for _, purpose := range []metadata.RefreshPurpose{metadata.RefreshOnDemand, metadata.RefreshRecurring,
		metadata.RefreshDiscovery, metadata.RefreshInterest} {
		got := metadata.ClassifyRunFailure(&metadata.RunFailure{Code: "rate_limited", Cause: metadata.ErrProviderFailed,
			RetryAt: later}, purpose, now)
		if !got.Hold.Equal(later) {
			t.Fatalf("%q throttle hold = %v, want %v", purpose, got.Hold, later)
		}
		bare := metadata.ClassifyRunFailure(&metadata.RunFailure{Code: "rate_limited", Cause: metadata.ErrProviderFailed},
			purpose, now)
		if !bare.Hold.Equal(now.Add(time.Minute)) {
			t.Fatalf("%q bare throttle hold = %v, want a minute", purpose, bare.Hold)
		}
	}
	if got := metadata.ClassifyRunFailure(&metadata.RunFailure{Code: "timeout", Cause: metadata.ErrProviderFailed,
		RetryAt: later}, metadata.RefreshOnDemand, now); !got.Hold.IsZero() {
		t.Fatalf("only a throttle holds the provider: %v", got.Hold)
	}
}
