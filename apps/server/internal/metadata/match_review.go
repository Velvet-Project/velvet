package metadata

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// MatchReviewStore holds Match Review's candidates and owns the decision
// transaction: the alias attach or detach, the refresh target, the links a
// scene-data linking decision adds, and the match_reviewed event.
type MatchReviewStore interface {
	GetMetadataProvider(context.Context, string) (storage.MetadataProvider, error)
	ListMetadataMatchCandidatesOfKind(context.Context, string, string, string, string, int) ([]storage.MetadataMatchCandidate, error)
	GetMetadataMatchCandidate(context.Context, string, string) (storage.MetadataMatchCandidate, error)
	DecideMetadataMatchCandidate(context.Context, storage.MetadataMatchDecisionParams) (storage.MetadataMatchCandidate, error)
}

// matchReviewListLimit bounds the candidates one entity lists for review.
const matchReviewListLimit = 100

// CandidateQuery selects one entity's candidates from one provider. An empty
// Status lists every candidate state. Kind is identity (search candidates,
// the default) or linking (a scene's studio conflicts and name ties).
type CandidateQuery struct {
	ProviderID, EntityID, Status, Kind string
}

// ReviewDecision is an operator's decision on one candidate: matched,
// unmatched or keep_separate for a search candidate or a tie, replace or
// keep for a studio conflict. EntityID is the local entity a tie is matched
// to.
type ReviewDecision struct {
	ProviderID, CandidateID, Decision, EntityID, Actor string
}

// ReviewCandidate is the public shape of a Match Review candidate. Its
// evidence keeps each image's id and size but never the provider's image URL;
// CandidateImage serves the image instead.
type ReviewCandidate storage.MetadataMatchCandidate

// matchReviewRuns is what a run's review gate needs from storage: it records
// candidates and reads the operator's decisions.
type matchReviewRuns interface {
	UpsertMetadataMatchCandidates(context.Context, string, string, string, []storage.MetadataMatchCandidateInput, time.Time) ([]storage.MetadataMatchCandidate, error)
	GetMetadataMatchDecision(context.Context, string, string, string) (string, error)
}

// MatchReview owns Match Review. Its operator side is how an operator leaves
// it: the candidates they see, the candidate images Core proxies, and their
// decisions. Its run side is the review gate Service.run calls: whether a
// run asks its provider to hold results, when a run awaits Match Review, and
// whether an operator's decisions admit what a run returned. It never reads
// or writes the Provider Hold.
type MatchReview struct {
	store  MatchReviewStore
	runs   matchReviewRuns
	images *Service
}

// NewMatchReview builds Match Review over store, downloading candidate images
// through service's provider bindings.
func NewMatchReview(store MatchReviewStore, service *Service) *MatchReview {
	return &MatchReview{store: store, images: service}
}

// Candidates lists an entity's candidates in their public shape.
func (review *MatchReview) Candidates(ctx context.Context, query CandidateQuery) ([]ReviewCandidate, error) {
	kind := query.Kind
	if kind == "" {
		kind = storage.MetadataMatchKindIdentity
	} else if kind != storage.MetadataMatchKindIdentity && kind != storage.MetadataMatchKindLinking {
		return nil, storage.ErrMetadataClaimInvalid
	}
	items, err := review.store.ListMetadataMatchCandidatesOfKind(ctx, query.ProviderID, query.EntityID, query.Status,
		kind, matchReviewListLimit)
	if err != nil {
		return nil, err
	}
	candidates := make([]ReviewCandidate, len(items))
	for index, item := range items {
		candidates[index] = publicReviewCandidate(item)
	}
	return candidates, nil
}

// Decide records an operator's decision and returns the decided candidate in
// its public shape. An unavailable candidate can't be matched.
func (review *MatchReview) Decide(ctx context.Context, decision ReviewDecision) (ReviewCandidate, error) {
	item, err := review.store.DecideMetadataMatchCandidate(ctx, storage.MetadataMatchDecisionParams{
		ProviderID: decision.ProviderID, CandidateID: decision.CandidateID, Decision: decision.Decision,
		EntityID: decision.EntityID, Actor: decision.Actor})
	if err != nil {
		return ReviewCandidate{}, err
	}
	return publicReviewCandidate(item), nil
}

// CandidateImage downloads a candidate's first image from an approved
// provider image host. The provider must be enabled with outbound access, and
// the candidate must still be available.
func (review *MatchReview) CandidateImage(ctx context.Context, providerID, candidateID string) (MatchCandidateImage, error) {
	provider, err := review.store.GetMetadataProvider(ctx, providerID)
	if err != nil || !provider.Enabled || !provider.OutboundEnabled {
		return MatchCandidateImage{}, ErrOutboundDisabled
	}
	candidate, err := review.store.GetMetadataMatchCandidate(ctx, providerID, candidateID)
	if err != nil {
		if errors.Is(err, storage.ErrMetadataMatchNotFound) {
			return MatchCandidateImage{}, ErrMatchCandidateNotFound
		}
		return MatchCandidateImage{}, ErrProviderFailed
	}
	if !candidate.Available {
		return MatchCandidateImage{}, ErrInvalidResult
	}
	if provider.RequiresFilm() {
		target, err := review.images.resolveRunEntity(ctx, provider, candidate.EntityID)
		if err != nil || target.libraryID != provider.LibraryID || (!provider.IsTMDBPerson(target.entity.Kind) && target.contentType != "film") {
			return MatchCandidateImage{}, ErrContentIneligible
		}
	}
	return review.images.fetchCandidateImage(ctx, provider, candidate)
}

// reviewRun is what the review gate sees of a run: the provider, the Core
// entity and the entity as the provider was asked about it.
type reviewRun struct {
	provider storage.MetadataProvider
	entityID string
	entity   providerEntity
	// search reports an operator's search query, which always replaces the
	// entity's own name and identity.
	search bool
	// linkedProviderID and ownName are the entity's provider identity and
	// name before a search replaced them.
	linkedProviderID, ownName string
}

// holdsSearch reports whether a run asks its provider to hold its results
// for review. Only a search does; whether a search holds is then the
// provider's decision.
func (review *MatchReview) holdsSearch(options RunOptions) bool {
	return options.ExternalID == "" && options.SearchQuery != ""
}

// await records candidates and ends the run: it awaits Match Review.
func (review *MatchReview) await(ctx context.Context, run reviewRun,
	candidates []storage.MetadataMatchCandidateInput) *RunFailure {
	if failure := review.record(ctx, run, candidates); failure != nil {
		return failure
	}
	return &RunFailure{Code: "match_review_required", Cause: ErrAmbiguousMatch}
}

func (review *MatchReview) record(ctx context.Context, run reviewRun,
	candidates []storage.MetadataMatchCandidateInput) *RunFailure {
	if _, err := review.runs.UpsertMetadataMatchCandidates(ctx, run.provider.ID, run.entityID, run.entity.Kind,
		candidates, time.Now().UTC()); err != nil {
		return &RunFailure{Code: "match_review_record_failed", Cause: err}
	}
	return nil
}

// admits decides whether a run's claims may apply. In order:
//
//   - A gallery-importing provider's performer or studio gallery from an
//     identity that is neither linked nor matched awaits Match Review. A
//     stash-box studio search whose match is exact (see exactStudioMatch)
//     also approves that studio's gallery, as a linked studio does outside
//     a search.
//   - A stash-box studio search records the found studio as a candidate and
//     applies its claims only on an exact match (see exactStudioMatch);
//     otherwise it awaits Match Review.
//   - An unmatched or keep_separate decision on an identity the run returned
//     fails the run as match_rejected_by_operator.
//
// It reports whether the run's galleries may import; a nil failure admits
// the claims.
func (review *MatchReview) admits(ctx context.Context, run reviewRun,
	claims []storage.ProviderMetadataClaim) (bool, *RunFailure) {
	entity := run.entity
	galleryApproved := GalleryPullApproved(entity.Kind, entity.ProviderID, "")
	if run.provider.ImportsProviderGalleries() {
		if _, imageSet, ok := entityImageSetFromClaims(claims); ok {
			decision, err := review.runs.GetMetadataMatchDecision(ctx, run.provider.ID, run.entityID, imageSet.externalID())
			if err != nil {
				return false, &RunFailure{Code: "match_decision_unavailable", Cause: err}
			}
			galleryApproved = GalleryPullApproved(entity.Kind, entity.ProviderID, decision)
			if !galleryApproved && exactStudioGallery(run, claims, imageSet, decision) {
				galleryApproved = true
			}
			if !galleryApproved {
				return false, review.await(ctx, run, []storage.MetadataMatchCandidateInput{
					galleryMatchCandidate(run, claims, imageSet)})
			}
		}
	}
	if run.provider.ClaimAdapter() == storage.MetadataProviderAdapterStashBox &&
		entity.Kind == string(storage.CatalogEntityStudio) && run.search {
		candidate := namedMatchCandidateFromClaims(claims, externalAliasID(claims), entity.Name)
		if candidate.ExternalID == "" {
			return false, &RunFailure{Code: "match_review_required", Cause: ErrAmbiguousMatch}
		}
		decision, err := review.runs.GetMetadataMatchDecision(ctx, run.provider.ID, run.entityID, candidate.ExternalID)
		if err != nil {
			return false, &RunFailure{Code: "match_decision_unavailable", Cause: err}
		}
		// An operator's rejection is recorded and then fails the run below.
		rejected := decision == storage.MetadataMatchUnmatched || decision == storage.MetadataMatchKeepSeparate
		if !rejected && !exactStudioMatch(run, claims, candidate.ExternalID, decision) {
			return false, review.await(ctx, run, []storage.MetadataMatchCandidateInput{candidate})
		}
		if failure := review.record(ctx, run, []storage.MetadataMatchCandidateInput{candidate}); failure != nil {
			return false, failure
		}
	}
	for _, providerClaim := range claims {
		if providerClaim.Field != "external_alias" {
			continue
		}
		var alias struct {
			ExternalID string `json:"externalId"`
		}
		if err := json.Unmarshal(providerClaim.ValueJSON, &alias); err != nil || (run.provider.IsTMDBPerson(entity.Kind) && alias.ExternalID != entity.ProviderID) {
			return false, &RunFailure{Code: "invalid_alias", Cause: ErrInvalidResult}
		}
		decision, err := review.runs.GetMetadataMatchDecision(ctx, run.provider.ID, run.entityID, alias.ExternalID)
		if err != nil {
			return false, &RunFailure{Code: "match_decision_unavailable", Cause: err}
		}
		if decision == storage.MetadataMatchUnmatched || decision == storage.MetadataMatchKeepSeparate {
			return false, &RunFailure{Code: "match_rejected_by_operator", Cause: ErrAmbiguousMatch}
		}
		// Find by ID is a lookup. Only refresh a performer once the operator
		// has linked the person, or cast credits have already established it.
		if run.provider.IsTMDBPerson(entity.Kind) && alias.ExternalID != run.linkedProviderID && decision != storage.MetadataMatchMatched {
			return false, review.await(ctx, run, []storage.MetadataMatchCandidateInput{namedMatchCandidateFromClaims(claims, alias.ExternalID, entity.Name)})
		}
	}
	return galleryApproved, nil
}

// exactStudioGallery reports whether a stash-box studio search's gallery
// belongs to a studio the search matched exactly, so it imports without
// Match Review. An operator's rejection is never
// exact, and the gallery must be the found studio's own.
func exactStudioGallery(run reviewRun, claims []storage.ProviderMetadataClaim, imageSet providerEntityImageSet,
	decision string) bool {
	if run.provider.ClaimAdapter() != storage.MetadataProviderAdapterStashBox ||
		run.entity.Kind != string(storage.CatalogEntityStudio) || !run.search {
		return false
	}
	externalID := externalAliasID(claims)
	if externalID == "" || externalID != imageSet.externalID() ||
		decision == storage.MetadataMatchUnmatched || decision == storage.MetadataMatchKeepSeparate {
		return false
	}
	return exactStudioMatch(run, claims, externalID, decision)
}

// galleryMatchCandidate is the candidate an unapproved gallery records: the
// studio or performer the provider described, or the name alone.
func galleryMatchCandidate(run reviewRun, claims []storage.ProviderMetadataClaim,
	imageSet providerEntityImageSet) storage.MetadataMatchCandidateInput {
	switch run.entity.Kind {
	case string(storage.CatalogEntityStudio):
		return namedMatchCandidateFromClaims(claims, imageSet.externalID(), run.entity.Name)
	case string(storage.CatalogEntityPerformer):
		return performerMatchCandidateFromClaims(claims, imageSet.externalID(), run.entity.Name, len(imageSet.Images))
	}
	return storage.MetadataMatchCandidateInput{ExternalID: imageSet.externalID(), DisplayName: run.entity.Name,
		EvidenceJSON: safeEventDetail(map[string]any{"nameOnly": true, "imageCount": len(imageSet.Images),
			"provider": run.provider.Key})}
}

// publicReviewCandidate keeps provider image URLs server-side. Core-built
// candidates keep images at the top level, plugin candidates under
// sourceEvidence. Evidence that isn't a JSON object is returned unchanged.
func publicReviewCandidate(item storage.MetadataMatchCandidate) ReviewCandidate {
	var evidence map[string]any
	if json.Unmarshal(item.EvidenceJSON, &evidence) != nil {
		return ReviewCandidate(item)
	}
	stripCandidateImageURLs(evidence)
	if source, ok := evidence["sourceEvidence"].(map[string]any); ok {
		stripCandidateImageURLs(source)
	}
	if encoded, err := json.Marshal(evidence); err == nil {
		item.EvidenceJSON = encoded
	}
	return ReviewCandidate(item)
}

// stripCandidateImageURLs keeps only each image's id, width and height.
func stripCandidateImageURLs(evidence map[string]any) {
	images, ok := evidence["images"].([]any)
	if !ok {
		return
	}
	publicImages := make([]map[string]any, 0, len(images))
	for _, rawImage := range images {
		image, ok := rawImage.(map[string]any)
		if !ok {
			continue
		}
		publicImage := make(map[string]any, 3)
		for _, key := range []string{"id", "width", "height"} {
			if value, exists := image[key]; exists {
				publicImage[key] = value
			}
		}
		publicImages = append(publicImages, publicImage)
	}
	evidence["images"] = publicImages
}

// checkPortraitIdentity handles a provider redirect during an image-only pull.
// These pulls never publish aliases. A new survivor therefore needs review
// before download, even when the old identity was linked and returned no set.
func (review *MatchReview) checkPortraitIdentity(ctx context.Context, run reviewRun, claims []storage.ProviderMetadataClaim, aliases []storage.CatalogEntityAlias) *RunFailure {
	id := externalAliasID(claims)
	_, set, found := entityImageSetFromClaims(claims)
	if found {
		if id != "" && set.externalID() != id {
			return &RunFailure{Code: "invalid_result", Cause: ErrInvalidResult}
		}
		id = set.externalID()
	}
	if id == "" || id == run.entity.ProviderID {
		return nil
	}
	endpoint := storage.StashBoxEndpointNamespace(run.provider.Endpoint, "performer")
	for _, alias := range aliases {
		if alias.ExternalID == id && alias.RetiredInto == "" && (alias.Namespace == run.provider.Key || alias.Namespace == endpoint) {
			return nil
		}
	}
	decision, err := review.runs.GetMetadataMatchDecision(ctx, run.provider.ID, run.entityID, id)
	if err != nil {
		return &RunFailure{Code: "match_decision_unavailable", Cause: err}
	}
	switch decision {
	case storage.MetadataMatchMatched:
		return nil
	case storage.MetadataMatchUnmatched, storage.MetadataMatchKeepSeparate:
		return &RunFailure{Code: "match_rejected_by_operator", Cause: ErrAmbiguousMatch}
	}
	return review.await(ctx, run, []storage.MetadataMatchCandidateInput{performerMatchCandidateFromClaims(claims, id, run.entity.Name, len(set.Images))})
}
