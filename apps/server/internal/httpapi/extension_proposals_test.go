package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type extensionProposalStoreStub struct {
	proposal    storage.ExtensionRelationshipProposal
	portrait    storage.ProviderPortraitCandidate
	decision    string
	actor       string
	performerID string
}

func (store *extensionProposalStoreStub) ListProviderPortraitCandidatePageForPerformer(_ context.Context,
	_ string, performerID, _ string, _ int) ([]storage.ProviderPortraitCandidate, string, error) {
	store.performerID = performerID
	return []storage.ProviderPortraitCandidate{store.portrait}, "", nil
}

func (store *extensionProposalStoreStub) ListProviderPortraitCandidates(context.Context, string,
	int) ([]storage.ProviderPortraitCandidate, error) {
	return []storage.ProviderPortraitCandidate{store.portrait}, nil
}

func (store *extensionProposalStoreStub) ValidateProviderPortraitEvidence(context.Context, string, string,
	string, string) (bool, error) {
	return true, nil
}

func (store *extensionProposalStoreStub) ListExtensionRelationshipProposals(context.Context, string, string,
	string, int) ([]storage.ExtensionRelationshipProposal, error) {
	return []storage.ExtensionRelationshipProposal{store.proposal}, nil
}

func (store *extensionProposalStoreStub) ReviewExtensionRelationshipProposal(_ context.Context, _, _ string,
	decision, actor string) (storage.ExtensionRelationshipProposal, error) {
	store.decision, store.actor = decision, actor
	now := time.Now().UTC()
	store.proposal.Status, store.proposal.ReviewedAt = decision, &now
	return store.proposal, nil
}

func TestExtensionRelationshipProposalsRequireAdminHumanReview(t *testing.T) {
	const libraryID = "018f4b37-3f0c-7d7f-a3a6-11503f7ce227"
	const proposalID = "018f4b37-3f0c-7d7f-a3a6-11503f7ce228"
	store := &extensionProposalStoreStub{proposal: storage.ExtensionRelationshipProposal{
		ID: proposalID, ExtensionID: "app.velvetproject.people-identification", LibraryID: libraryID,
		TargetKind: "image", TargetID: "018f4b37-3f0c-7d7f-a3a6-11503f7ce229",
		EntityID: "018f4b37-3f0c-7d7f-a3a6-11503f7ce230", DetectionID: "face-1",
		EvidenceDigest: strings.Repeat("a", 64), Confidence: .94, Separation: .2,
		Status: "review_required", CreatedAt: time.Now().UTC(), UpdatedAt: time.Now().UTC(),
	}, portrait: storage.ProviderPortraitCandidate{LibraryID: libraryID,
		ImageID:     "018f4b37-3f0c-7d7f-a3a6-11503f7ce231",
		PerformerID: "018f4b37-3f0c-7d7f-a3a6-11503f7ce230",
		ProviderID:  "provider-1", ProviderName: "Portrait provider", EvidenceDigest: strings.Repeat("b", 64)}}
	path := "/api/v1/libraries/" + libraryID + "/extension-relationship-proposals"
	user := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ExtensionProposals: store,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "ordinary-user", Roles: []string{"user"}}},
	})
	denied := httptest.NewRecorder()
	user.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodGet, path, nil))
	if denied.Code != http.StatusForbidden {
		t.Fatalf("ordinary user listed biometric proposals: %d %s", denied.Code, denied.Body.String())
	}
	deniedPortraits := httptest.NewRecorder()
	user.Routes().ServeHTTP(deniedPortraits, httptest.NewRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/provider-portrait-candidates", nil))
	if deniedPortraits.Code != http.StatusForbidden {
		t.Fatalf("ordinary user listed provider portraits: %d %s", deniedPortraits.Code, deniedPortraits.Body.String())
	}

	audit := &timedActionAuditStore{}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		ExtensionProposals: store,
		Audit:              audit,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "private-admin-subject", Roles: []string{"admin"}}},
	})
	listed := httptest.NewRecorder()
	admin.Routes().ServeHTTP(listed, httptest.NewRequest(http.MethodGet, path+"?status=review_required&limit=25", nil))
	if listed.Code != http.StatusOK || !strings.Contains(listed.Body.String(), `"status":"review_required"`) ||
		strings.Contains(listed.Body.String(), "private-admin-subject") {
		t.Fatalf("admin proposal list failed or leaked identity: %d %s", listed.Code, listed.Body.String())
	}
	portraits := httptest.NewRecorder()
	admin.Routes().ServeHTTP(portraits, httptest.NewRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/provider-portrait-candidates", nil))
	if portraits.Code != http.StatusOK || !strings.Contains(portraits.Body.String(), `"providerName":"Portrait provider"`) ||
		!strings.Contains(portraits.Body.String(), `"evidenceDigest":"`+strings.Repeat("b", 64)+`"`) {
		t.Fatalf("admin provider portrait list failed: %d %s", portraits.Code, portraits.Body.String())
	}
	filteredPortraits := httptest.NewRecorder()
	admin.Routes().ServeHTTP(filteredPortraits, httptest.NewRequest(http.MethodGet,
		"/api/v1/libraries/"+libraryID+"/provider-portrait-candidates?performerId="+store.portrait.PerformerID, nil))
	if filteredPortraits.Code != http.StatusOK || store.performerID != store.portrait.PerformerID ||
		!strings.Contains(filteredPortraits.Body.String(), `"imageUrl":"/api/v1/libraries/`) {
		t.Fatalf("performer portrait filter failed: %d performer=%q body=%s", filteredPortraits.Code,
			store.performerID, filteredPortraits.Body.String())
	}
	audit.events = nil

	reviewed := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodPost, path+"/"+proposalID+"/review",
		strings.NewReader(`{"decision":"confirmed"}`))
	request.Header.Set("Content-Type", "application/json")
	request.Header.Set("Velvet-API-Version", "v1")
	admin.Routes().ServeHTTP(reviewed, request)
	if reviewed.Code != http.StatusOK || store.decision != "confirmed" || len(store.actor) != 64 ||
		!strings.Contains(reviewed.Body.String(), `"status":"confirmed"`) {
		t.Fatalf("admin proposal review failed: %d decision=%q actor=%q body=%s",
			reviewed.Code, store.decision, store.actor, reviewed.Body.String())
	}
	if len(audit.events) != 2 || audit.events[0].Outcome != "attempted" || audit.events[1].Outcome != "succeeded" ||
		!strings.Contains(audit.events[1].Action, "extension-relationship-proposals") {
		t.Fatalf("proposal review audit was incomplete: %#v", audit.events)
	}
}
