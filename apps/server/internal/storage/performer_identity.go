package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/url"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

// Cross-provider performer identity. Each metadata provider's scene match creates
// its own local performer when nothing local matches it, so one person can end up as one record
// per provider, often on the same scene. By design, such records
// merge automatically on strong evidence, cross-checking alternate names both ways.
//
// Two performers are compared when their name key sets intersect: each set is the record's own
// name and every alias (from any provider's aliases claim, or an active alias override), keyed by
// namekey.Key, the name match key every other match uses. If both hold StashDB IDs, StashDB lists
// two people and they are merged only if StashDB joins their IDs. Other providers can list one
// person more than once, so two records holding their IDs may still be one.
//
// A shared scene, a link from one record to the other's provider record, or a link to the same
// page on a known profile site corroborates the name. Different known genders, birth dates more
// than a day apart, different countries, or disambiguations sharing no word contradict it. An
// operator's earlier unmerge of the pair, or a keep_separate on a Match Review item naming both,
// permanently separates the pair.
//
//   - corroborated and uncontradicted: merged automatically, by the local entity merge (so it is
//     reversible with UnmergeCatalogEntity), with the evidence in the merge event;
//   - a bare name match, or a corroborated one with a data contradiction: proposed in Match Review;
//   - otherwise skipped, with the reason.
//
// A qualifying provider-ID re-home takes precedence over a scene fold. The fold corrects the
// credit on one scene, leaving both performers' IDs in place. Independent evidence can still
// support a whole-record merge.
//
// The survivor is the record with more scenes, then more claims, then the older one.

// Skip reasons for a pair that is neither merged nor proposed.
const (
	PerformerIdentityOperatorSeparated = "operator_separated"
	PerformerIdentitySameProvider      = "same_provider"
	PerformerIdentityContradicted      = "contradicted_without_corroboration"
	PerformerIdentityNoProvider        = "not_from_a_provider"
	// PerformerIdentityAwaitingReview is a name-only pair an earlier check proposed, waiting for an
	// administrator, which no check acts on.
	PerformerIdentityAwaitingReview = "awaiting_review"
)

// Corroborations and contradictions named in the evidence.
const (
	performerIdentitySharedScene      = "shared_scene"
	performerIdentityLinksOtherRecord = "links_other_record"
	performerIdentitySharedProfile    = "shared_third_party_profile"
	// A provider other than StashDB redirected one record's ID to the other's.
	performerIdentityProviderRedirect = "provider_redirect"
	performerIdentityGenderDiffers    = "gender_differs"
	performerIdentityBirthDateDiffers = "birth_date_differs"
	performerIdentityCountryDiffers   = "country_differs"
	performerIdentityTMDBPeopleDiffer = "tmdb_people_differ"
	// performerIdentityStashDBJoined is StashDB's own word that the two records' StashDB IDs are
	// one performer; performerIdentityStashDBPeopleDiffer is StashDB listing them as two.
	performerIdentityStashDBJoined         = "stashdb_joined"
	performerIdentityStashDBPeopleDiffer   = "stashdb_people_differ"
	performerIdentityAmbiguousStashDB      = "ambiguous_stashdb_performer"
	performerIdentityDisambiguationDiffers = "disambiguation_differs"
)

// PerformerIdentityMergeReason is the merge event reason of an automatic cross-provider merge.
const PerformerIdentityMergeReason = "automatic: cross-provider match"

// MetadataMatchKindPerformerIdentity proposes that two performers from different providers are
// one person.
const MetadataMatchKindPerformerIdentity = "performer_identity"

// ErrPerformerStashDBAmbiguous protects scene credits shared with competing StashDB performers.
var ErrPerformerStashDBAmbiguous = errors.New("multiple StashDB performers match the scene credits")

// performerIdentityCandidateLimit bounds the merges one check makes, and is the page size of the
// candidate walk, which pages past it (the walk stopped at the first page).
const performerIdentityCandidateLimit = 50

// PerformerIdentityMerge is one automatic merge.
type PerformerIdentityMerge struct {
	SurvivorID, SourceID string
}

// PerformerIdentityPair is a pair proposed in Match Review.
type PerformerIdentityPair struct {
	EntityID, OtherID string
}

// PerformerIdentitySkip is a candidate left alone, with the reason.
type PerformerIdentitySkip struct {
	EntityID, OtherID, Reason string
}

// PerformerIdentityOutcome is what reconciling one performer did, or would do.
type PerformerIdentityOutcome struct {
	Repointed  []PerformerIdentityRedirect
	Rehomed    []PerformerIdentityCorrection
	SceneFolds []PerformerIdentityCorrection
	Merged     []PerformerIdentityMerge
	Proposed   []PerformerIdentityPair
	Skipped    []PerformerIdentitySkip
	// Parked are redirect chains not followed, for an operator to review: one that loops, or one
	// longer than providerRedirectHopLimit.
	Parked []PerformerIdentityParked
}

// PerformerIdentityParked is a provider redirect chain Core did not follow.
type PerformerIdentityParked struct {
	EntityID, Namespace, Reason string
	// Chain is the IDs followed from the record's ID, in order.
	Chain []string
}

// Reasons a redirect chain is parked.
const (
	PerformerIdentityRedirectCycle    = "redirect_cycle"
	PerformerIdentityRedirectTooLong  = "redirect_chain_too_long"
	PerformerIdentityRedirectConflict = "redirect_conflict"
)

// providerRedirectHopLimit is the longest provider redirect chain Core follows.
const providerRedirectHopLimit = 10

// performerProfile is what the rule reads about one performer.
type performerProfile struct {
	stashTMDBID              string
	tmdbPersonIDs            []string
	entity                   CatalogEntity
	keys                     map[string]bool
	stashNames, stashAliases map[string]bool
	namespaces               map[string][]string // namespace -> external IDs
	urls                     map[string]bool     // normalized: host without www, then path, no scheme
	gender                   string
	birthDate                string
	country                  string
	// disambiguations are every provider's disambiguation of the record ("Pebble Society, 2017").
	disambiguations []string
	scenes          int64
	claims          int64
}

// performerIdentityEvidence is recorded in the merge event or the Match Review item.
type performerIdentityEvidence struct {
	Rule           string                       `json:"rule"`
	LocalEntityIDs []string                     `json:"localEntityIds"`
	NameKeys       []string                     `json:"nameKeys"`
	Corroborations []string                     `json:"corroborations"`
	Contradictions []string                     `json:"contradictions"`
	Entities       []performerIdentityEntityRef `json:"entities"`
	// StashDBPeople are, for a pair that both hold StashDB IDs StashDB has not joined, one ID of
	// each StashDB person: StashDB lists them as different performers, so the pair is only
	// proposed, and merging it is refused until StashDB joins them.
	StashDBPeople []string                      `json:"stashdbPeople,omitempty"`
	Resolution    string                        `json:"resolution,omitempty"`
	Rehomes       []PerformerIdentityCorrection `json:"rehomes,omitempty"`
	RehomeInputs  string                        `json:"rehomeInputs,omitempty"`
	// RetargetedFrom names, on a provider ID move, the destinations a merge folded into the move's
	// destination since the card was written: the card the operator saw named another record, so
	// Move ID refuses it until the identity check proposes the move again (decidePerformerRehomeTx).
	RetargetedFrom []string                `json:"retargetedFrom,omitempty"`
	StudioNetworks []PerformerRepairStudio `json:"studioNetworks,omitempty"`
	// SplitEventIDs name the name-only splits whose suggestion this item carries: the split that
	// proposed the pair, and those of suggestions a merge collapsed onto the same pair. Undoing one
	// takes its ID off, wherever merges have moved the item since, and the item goes with the last.
	SplitEventIDs []string `json:"splitEventIds,omitempty"`
}

type performerIdentityEntityRef struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Namespaces []string `json:"namespaces"`
}

// performerIdentityVerdict is the rule's answer for one pair.
type performerIdentityVerdict struct {
	outcome  string // merge, propose, skip
	reason   string // skip reason
	evidence performerIdentityEvidence
}

// ReconcilePerformerIdentity compares a performer with the library's performers that share a name
// or alias and come from another provider, and merges, proposes or skips each. A performer merged
// away is followed to its survivor, so one call settles every automatic merge the evidence
// supports.
//
// With apply, each merge commits in its own transaction, and the survivor is read again before the
// check continues (one transaction holding a merge's scene and outbox locks while
// the next merge asked for another performer's content category key deadlocked a concurrent
// refresh, and the merge was the victim). A step that loses a deadlock is retried. Without apply,
// the same steps run in one transaction that is rolled back, so a dry run reports what an apply
// does: every merge's survivor compared again, every decision made on the state the apply would
// see.
func (database *Database) ReconcilePerformerIdentity(ctx context.Context, entityID string, apply bool) (PerformerIdentityOutcome, error) {
	if apply {
		outcome, _, err := database.reconcilePerformerIdentity(ctx, nil, entityID, time.Now().UTC(), performerIdentityLockWait)
		return outcome, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return PerformerIdentityOutcome{}, fmt.Errorf("begin performer identity dry run: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	outcome, _, err := database.reconcilePerformerIdentity(ctx, tx, entityID, time.Now().UTC(), performerIdentityLockWait)
	return outcome, err
}

// reconcilePerformerIdentity runs the check from entityID. With dry nil it applies, one
// transaction per step; otherwise every step runs in dry, which the caller rolls back.
// The boolean reports whether a target was checked.
func (database *Database) reconcilePerformerIdentity(ctx context.Context, dry *sql.Tx, entityID string,
	now time.Time, lockMode performerIdentityLockMode) (PerformerIdentityOutcome, bool, error) {
	outcome := PerformerIdentityOutcome{}
	checked := false
	current := entityID
	for steps := 0; steps < performerIdentityCandidateLimit; steps++ {
		var step PerformerIdentityOutcome
		next, merged, done := "", false, false
		var targetFound bool
		err := database.performerIdentityStep(ctx, dry, func(tx *sql.Tx) error {
			step, next, merged, done = PerformerIdentityOutcome{}, "", false, false
			// A pair is decided once per state of its records, so once per step: every merge ends a
			// step and changes the survivor's names, IDs and scenes, even when it keeps its ID, and
			// every pair is decided again after one (A proposed B, then absorbed C,
			// which shares a scene with B, and A/B stayed proposed).
			decided := map[string]bool{}
			namesakes := performerNamesakeCache{}
			entity, found, err := database.lockedPerformerIdentityTargetTx(ctx, tx, current, lockMode)
			targetFound = found
			if err != nil || !found {
				done = true
				return err
			}
			// The provider's own word first: a redirect it stated decides the pair it names. After a
			// merge the survivor may hold the other record's redirects too.
			if next, merged, err = database.followProviderRedirectsTx(ctx, tx, entity, true, &step, now); err != nil || merged {
				return err
			}
			// A pair a redirect decided is not decided again by name: a contradicted redirect from
			// another provider is proposed, and the name check would only call it contradicted.
			for _, pair := range step.Proposed {
				decided[pair.EntityID+"\x00"+pair.OtherID], decided[pair.OtherID+"\x00"+pair.EntityID] = true, true
			}
			if err := database.revalidatePerformerSuppressionsTx(ctx, tx, entity.LibraryID,
				`(entity_id = ? OR retained_entity_id = ?)`, next, next); err != nil {
				return err
			}
			profile, err := database.performerProfileTx(ctx, tx, next)
			if err != nil {
				return err
			}
			corrections, err := database.performerRehomesTx(ctx, tx, profile, "")
			if err != nil {
				return err
			}
			automatic := slices.DeleteFunc(slices.Clone(corrections), func(c PerformerIdentityCorrection) bool { return c.Proposal != "" })
			if next, merged, err = database.reconcilePerformerCorrectionsTx(ctx, tx, profile.entity.LibraryID,
				profile.entity.ID, automatic, decided, &step, now); err != nil || merged {
				return err
			}
			if next, merged, err = database.reconcilePerformerSceneFoldTx(ctx, tx, profile, decided, &step, now); err != nil || merged {
				return err
			}
			if next, merged, err = database.reconcilePerformerCorrectionsTx(ctx, tx, profile.entity.LibraryID,
				profile.entity.ID, corrections, decided, &step, now); err != nil || merged {
				return err
			}
			// Nothing moved, so every move of the record's IDs was just proposed.
			if err := database.prunePerformerCheckRehomesTx(ctx, tx, profile.entity.LibraryID, corrections, now); err != nil {
				return err
			}
			for after := ""; ; {
				candidates, err := database.performerIdentityCandidatesTx(ctx, tx, profile, after)
				if err != nil {
					return err
				}
				if len(candidates) == 0 {
					break
				}
				page := len(candidates)
				after = candidates[page-1]
				if merged, err = database.decidePerformerIdentityCandidatesTx(ctx, tx, profile, candidates, decided, namesakes,
					&step, &next, now); err != nil || merged {
					return err
				}
				if page < performerIdentityCandidateLimit {
					break
				}
			}
			done = true
			return nil
		})
		if err != nil {
			return outcome, checked, err
		}
		checked = checked || targetFound
		outcome.absorb(step)
		if !merged || done {
			return outcome, checked, nil
		}
		current = next
	}
	if len(outcome.SceneFolds) > 0 {
		err := database.performerIdentityStep(ctx, dry, func(tx *sql.Tx) error {
			return database.queuePerformerIdentityChecksTx(ctx, tx, now, current)
		})
		return outcome, checked, err
	}
	return outcome, checked, nil
}

// performerIdentityStep runs one step of the check: in dry when it is set, otherwise in a
// transaction of its own, retried when it loses a deadlock or a serialization conflict.
func (database *Database) performerIdentityStep(ctx context.Context, dry *sql.Tx, step func(*sql.Tx) error) error {
	if dry != nil {
		return step(dry)
	}
	for attempt := 0; ; attempt++ {
		tx, err := database.sql.BeginTx(ctx, nil)
		if err != nil {
			return fmt.Errorf("begin performer identity: %w", err)
		}
		err = step(tx)
		if err == nil {
			err = tx.Commit()
		} else {
			_ = tx.Rollback()
		}
		if err == nil || attempt >= 4 || !contentCategoryRetryable(err) {
			if err != nil {
				return fmt.Errorf("performer identity: %w", err)
			}
			return nil
		}
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(time.Duration(attempt+1) * 25 * time.Millisecond):
		}
	}
}

type performerIdentityLockMode int

const (
	performerIdentityLockWait performerIdentityLockMode = iota
	performerIdentityLockNowait
	performerIdentityLockBoundedWait
)

// lockedPerformerIdentityTargetTx takes the library's identity lock before reading the performer
// the check starts from (reading it first let a concurrent merge delete it between
// the read and the lock). A performer merged away is followed through its merge events to the
// survivor; one that no longer exists, or is not a performer, is no target.
func (database *Database) lockedPerformerIdentityTargetTx(ctx context.Context, tx *sql.Tx, entityID string, lockMode performerIdentityLockMode) (CatalogEntity, bool, error) {
	var libraryID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM catalog_entities WHERE id = ?
		UNION ALL SELECT library_id FROM catalog_entity_merge_events WHERE source_id = ? AND reversed_at = '' LIMIT 1`),
		entityID, entityID).Scan(&libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return CatalogEntity{}, false, nil
	}
	if err != nil {
		return CatalogEntity{}, false, fmt.Errorf("resolve performer library: %w", err)
	}
	switch lockMode {
	case performerIdentityLockNowait, performerIdentityLockBoundedWait:
		query := `SELECT id FROM libraries WHERE id=? FOR NO KEY UPDATE`
		if lockMode == performerIdentityLockNowait {
			query += " NOWAIT"
		} else if _, err := tx.ExecContext(ctx, fmt.Sprintf("SET LOCAL lock_timeout = %d", performerIdentityLockWaitBudget.Milliseconds())); err != nil {
			return CatalogEntity{}, false, fmt.Errorf("bound queued performer identity lock wait: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(query), libraryID); err != nil {
			return CatalogEntity{}, false, fmt.Errorf("acquire queued performer identity lock: %w", err)
		}
	case performerIdentityLockWait:
		if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
			return CatalogEntity{}, false, err
		}
	}
	resolved, err := database.resolveMergedCatalogEntityTx(ctx, tx, libraryID, entityID)
	if errors.Is(err, ErrCatalogEntityNotFound) {
		return CatalogEntity{}, false, nil
	}
	if err != nil {
		return CatalogEntity{}, false, err
	}
	entity, err := database.getCatalogEntityTx(ctx, tx, resolved)
	if errors.Is(err, ErrCatalogEntityNotFound) {
		return CatalogEntity{}, false, nil
	}
	if err != nil || entity.Kind != CatalogEntityPerformer {
		return CatalogEntity{}, false, err
	}
	return entity, true, nil
}

// resolveMergedCatalogEntityTx is ResolveMergedCatalogEntity in tx: the entity itself when it
// exists, else its survivor through the merge events, else ErrCatalogEntityNotFound.
func (database *Database) resolveMergedCatalogEntityTx(ctx context.Context, tx *sql.Tx, libraryID, id string) (string, error) {
	for seen := map[string]bool{}; !seen[id]; {
		seen[id] = true
		var exists int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM catalog_entities WHERE id = ? AND library_id = ?`),
			id, libraryID).Scan(&exists); err != nil {
			return "", fmt.Errorf("resolve merged catalog entity: %w", err)
		}
		if exists > 0 {
			return id, nil
		}
		var next string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT destination_id FROM catalog_entity_merge_events
			WHERE library_id = ? AND source_id = ? AND reversed_at = '' ORDER BY occurred_at DESC, id DESC LIMIT 1`),
			libraryID, id).Scan(&next)
		if errors.Is(err, sql.ErrNoRows) {
			return "", ErrCatalogEntityNotFound
		}
		if err != nil {
			return "", fmt.Errorf("resolve merged catalog entity: %w", err)
		}
		id = next
	}
	return "", ErrCatalogEntityNotFound
}

// absorb adds one step's outcome. A pair decided again (after a merge) keeps only its latest
// decision, and a decision naming a performer a later merge removed is dropped: it is decided
// again as its survivor's.
func (outcome *PerformerIdentityOutcome) absorb(step PerformerIdentityOutcome) {
	outcome.Repointed = append(outcome.Repointed, step.Repointed...)
	outcome.Rehomed = append(outcome.Rehomed, step.Rehomed...)
	outcome.SceneFolds = append(outcome.SceneFolds, step.SceneFolds...)
	for _, parked := range step.Parked {
		if !slices.ContainsFunc(outcome.Parked, func(seen PerformerIdentityParked) bool {
			return seen.EntityID == parked.EntityID && seen.Namespace == parked.Namespace
		}) {
			outcome.Parked = append(outcome.Parked, parked)
		}
	}
	pair := func(first, second string) string {
		if second < first {
			first, second = second, first
		}
		return first + "\x00" + second
	}
	for _, proposed := range step.Proposed {
		key := pair(proposed.EntityID, proposed.OtherID)
		outcome.forget(func(first, second string) bool { return pair(first, second) == key })
		outcome.Proposed = append(outcome.Proposed, proposed)
	}
	for _, skipped := range step.Skipped {
		key := pair(skipped.EntityID, skipped.OtherID)
		outcome.forget(func(first, second string) bool { return pair(first, second) == key })
		outcome.Skipped = append(outcome.Skipped, skipped)
	}
	for _, merge := range step.Merged {
		outcome.forget(func(first, second string) bool { return first == merge.SourceID || second == merge.SourceID })
		outcome.Merged = append(outcome.Merged, merge)
	}
}

// forget removes the proposals and skips whose pair matches.
func (outcome *PerformerIdentityOutcome) forget(matches func(first, second string) bool) {
	outcome.Proposed = slices.DeleteFunc(outcome.Proposed, func(item PerformerIdentityPair) bool { return matches(item.EntityID, item.OtherID) })
	outcome.Skipped = slices.DeleteFunc(outcome.Skipped, func(item PerformerIdentitySkip) bool { return matches(item.EntityID, item.OtherID) })
}

// decidePerformerIdentityCandidatesTx compares the profile with one page of candidates, and
// reports whether it merged one (current is then the survivor).
func (database *Database) decidePerformerIdentityCandidatesTx(ctx context.Context, tx *sql.Tx, profile performerProfile,
	candidates []string, decided map[string]bool, namesakes performerNamesakeCache, outcome *PerformerIdentityOutcome, current *string,
	now time.Time) (bool, error) {
	merged := false
	for _, candidateID := range candidates {
		if decided[profile.entity.ID+"\x00"+candidateID] {
			continue
		}
		other, err := database.performerProfileTx(ctx, tx, candidateID)
		if err != nil {
			return false, err
		}
		ambiguous := false
		for _, pair := range [][2]performerProfile{{profile, other}, {other, profile}} {
			source, peer := pair[0], pair[1]
			competing, err := database.performerNamesakesTx(ctx, tx, namesakes, source)
			if err != nil {
				return false, err
			}
			if len(competing.people) == 0 {
				continue
			}
			ambiguous = true
			// A check starting at a StashDB performer still gives cast-based
			// proposals precedence, including moves to its competing namesakes.
			if source.entity.ID == candidateID && peer.holdsStashDBID() {
				corrections, err := database.performerRehomesTx(ctx, tx, source, peer.entity.ID)
				if err != nil {
					return false, err
				}
				next, changed, err := database.reconcilePerformerCorrectionsTx(ctx, tx, source.entity.LibraryID,
					peer.entity.ID, corrections, decided, outcome, now)
				if err != nil || changed {
					*current = next
					return changed, err
				}
			}
			if err := database.proposeStashDBNamesakesTx(ctx, tx, source, competing.matches, decided, outcome, now); err != nil {
				return false, err
			}
		}
		if decided[profile.entity.ID+"\x00"+candidateID] {
			continue
		}
		decided[profile.entity.ID+"\x00"+candidateID] = true
		// Leave a name-only pair waiting unless the namesake review above refreshed its evidence; a
		// pair carrying a name-only split's ID waits even then.
		if waiting, err := database.nameOnlyProposalWaitingTx(ctx, tx, profile.entity.ID, candidateID, now); err != nil || waiting {
			if err != nil {
				return false, err
			}
			outcome.Skipped = append(outcome.Skipped, PerformerIdentitySkip{EntityID: profile.entity.ID, OtherID: candidateID,
				Reason: PerformerIdentityAwaitingReview})
			continue
		}
		verdict, err := database.performerIdentityVerdictTx(ctx, tx, profile, other)
		if err != nil {
			return false, err
		}
		corroborations := verdict.evidence.Corroborations
		bareProposal := verdict.outcome == "propose" && len(corroborations) == 0
		sceneOnlyMerge := verdict.outcome == "merge" && slices.Equal(corroborations, []string{performerIdentitySharedScene})
		if bareProposal || sceneOnlyMerge {
			covered, err := database.performerSceneFoldsCoverPairTx(ctx, tx, profile.entity.LibraryID, profile.entity.ID, candidateID)
			if err != nil {
				return false, err
			}
			if covered {
				// A folded scene settles only its own credit. Independent scenes and profile
				// links can still establish a whole-record match.
				if bareProposal {
					continue
				}
				verdict.outcome = "propose"
			}
		}
		if ambiguous && verdict.outcome != "skip" {
			verdict.outcome = "propose"
			verdict.evidence.Contradictions = append(verdict.evidence.Contradictions, performerIdentityAmbiguousStashDB)
		}
		switch verdict.outcome {
		case "skip":
			outcome.Skipped = append(outcome.Skipped, PerformerIdentitySkip{EntityID: profile.entity.ID, OtherID: other.entity.ID, Reason: verdict.reason})
		case "propose":
			outcome.Proposed = append(outcome.Proposed, PerformerIdentityPair{EntityID: profile.entity.ID, OtherID: other.entity.ID})
			if err := database.proposePerformerIdentityTx(ctx, tx, profile, other, verdict.evidence, now); err != nil {
				return false, err
			}
		case "merge":
			// A check starting at the StashDB holder must give the other record's
			// individual ID evidence the same precedence as a check starting there.
			if profile.holdsStashDBID() && !other.holdsStashDBID() {
				corrections, err := database.performerRehomesTx(ctx, tx, other, profile.entity.ID)
				if err != nil {
					return false, err
				}
				if len(corrections) > 0 {
					next, changed, err := database.reconcilePerformerCorrectionsTx(ctx, tx,
						profile.entity.LibraryID, profile.entity.ID, corrections, decided, outcome, now)
					*current = next
					if err != nil || changed {
						return changed, err
					}
					continue
				}
			}
			if !slices.Contains(verdict.evidence.Corroborations, performerIdentityStashDBJoined) {
				corrected, err := database.performerPairHasCorrectionTx(ctx, tx, profile.entity.LibraryID, profile.entity.ID, other.entity.ID)
				if err != nil {
					return false, err
				}
				if corrected {
					continue
				}
			}
			survivor, source := performerIdentitySurvivor(profile, other)
			outcome.Merged = append(outcome.Merged, PerformerIdentityMerge{SurvivorID: survivor.entity.ID, SourceID: source.entity.ID})
			encoded, err := json.Marshal(verdict.evidence)
			if err != nil {
				return false, fmt.Errorf("encode performer identity evidence: %w", err)
			}
			// The pair's own proposal settles first, with who decided it; the merge then moves the
			// source's other items to the survivor.
			reviewer := "system"
			if slices.Contains(verdict.evidence.Corroborations, performerIdentityStashDBJoined) {
				reviewer = PerformerIdentityUpstreamReviewer
			}
			if err := database.settlePerformerIdentityPairTx(ctx, tx, survivor.entity.ID, source.entity.ID, reviewer, now); err != nil {
				return false, err
			}
			if err := database.mergeCatalogEntitiesWithEvidenceTx(ctx, tx, survivor.entity.ID, source.entity.ID,
				PerformerIdentityMergeReason, string(encoded)); err != nil {
				return false, err
			}
			// The survivor now holds both records' names and IDs: compare it again.
			*current, merged = survivor.entity.ID, true
		}
		if merged {
			break
		}
	}
	return merged, nil
}

// Open one review item for each competing StashDB holder so each pair can be
// reviewed independently, regardless of the performer the check started from.
func (database *Database) proposeStashDBNamesakesTx(ctx context.Context, tx *sql.Tx, source performerProfile,
	matches []performerProfile, decided map[string]bool, outcome *PerformerIdentityOutcome, now time.Time) error {
	for _, match := range matches {
		first, second := source.entity.ID, match.entity.ID
		if decided[first+"\x00"+second] {
			continue
		}
		decided[first+"\x00"+second], decided[second+"\x00"+first] = true, true
		verdict, err := database.performerIdentityVerdictTx(ctx, tx, source, match)
		if err != nil {
			return err
		}
		if verdict.reason == PerformerIdentityOperatorSeparated || verdict.reason == PerformerIdentityNoProvider {
			continue
		}
		verdict.evidence.Contradictions = append(verdict.evidence.Contradictions, performerIdentityAmbiguousStashDB)
		if err := database.proposePerformerIdentityTx(ctx, tx, source, match, verdict.evidence, now); err != nil {
			return err
		}
		outcome.Proposed = append(outcome.Proposed, PerformerIdentityPair{EntityID: first, OtherID: second})
	}
	return nil
}

// performerProfileTx reads what the rule compares about one performer.
func (database *Database) performerProfileTx(ctx context.Context, tx *sql.Tx, entityID string) (performerProfile, error) {
	profiles, err := database.performerProfilesTx(ctx, tx, []string{entityID})
	if err != nil {
		return performerProfile{}, err
	}
	return profiles[entityID], nil
}

// performerProfilesTx reads the profiles of several performers in a fixed number of statements.
// A missing performer is ErrCatalogEntityNotFound, as for one.
func (database *Database) performerProfilesTx(ctx context.Context, tx *sql.Tx, entityIDs []string) (map[string]performerProfile, error) {
	ids := slices.Compact(slices.Sorted(slices.Values(entityIDs)))
	profiles := make(map[string]performerProfile, len(ids))
	if len(ids) == 0 {
		return profiles, nil
	}
	entities, err := tx.QueryContext(ctx, database.bind(`SELECT id, library_id, kind, name, description,
		parent_id, created_at, updated_at FROM catalog_entities WHERE id = ANY(CAST(? AS text[]))`), ids)
	if err != nil {
		return nil, fmt.Errorf("read performers: %w", err)
	}
	for entities.Next() {
		entity, err := scanCatalogEntity(entities)
		if err != nil {
			_ = entities.Close()
			return nil, err
		}
		profile := performerProfile{entity: entity, keys: map[string]bool{}, namespaces: map[string][]string{}, urls: map[string]bool{},
			stashNames: map[string]bool{}, stashAliases: map[string]bool{}}
		if key := namekey.Key(entity.Name); key != "" {
			profile.keys[key] = true
		}
		profiles[entity.ID] = profile
	}
	if err := entities.Close(); err != nil {
		return nil, err
	}
	if len(profiles) != len(ids) {
		return nil, ErrCatalogEntityNotFound
	}
	aliases, err := tx.QueryContext(ctx, database.bind(`SELECT entity_id, namespace, external_id,
		`+tmdbPersonAliasSQL("a")+` FROM catalog_entity_aliases a
		WHERE entity_id = ANY(CAST(? AS text[])) ORDER BY entity_id, namespace COLLATE "C", external_id COLLATE "C"`), ids)
	if err != nil {
		return nil, fmt.Errorf("read performer aliases: %w", err)
	}
	for aliases.Next() {
		var entityID, namespace, externalID string
		var tmdbPerson bool
		if err := aliases.Scan(&entityID, &namespace, &externalID, &tmdbPerson); err != nil {
			_ = aliases.Close()
			return nil, err
		}
		profile := profiles[entityID]
		profile.namespaces[namespace] = append(profile.namespaces[namespace], externalID)
		if tmdbPerson {
			profile.tmdbPersonIDs = append(profile.tmdbPersonIDs, externalID)
			profiles[entityID] = profile
		}
	}
	if err := aliases.Close(); err != nil {
		return nil, err
	}
	// Every provider's names and links count, not only the resolved ones: the cross-reference is
	// between records, and each provider's view of the person is evidence.
	claims, err := tx.QueryContext(ctx, database.bind(`SELECT entity_id, field_name, value_json, provider,
		ROW_NUMBER() OVER (PARTITION BY entity_id, field_name, provider ORDER BY `+observedOrderSQL("observed_at")+` DESC, id DESC) = 1
		FROM relational_metadata_claims WHERE entity_id = ANY(CAST(? AS text[]))
		AND field_name IN ('aliases', 'urls', 'disambiguation', 'name')
		UNION ALL SELECT entity_id, field_name, value_json, '', TRUE FROM metadata_overrides
		WHERE entity_id = ANY(CAST(? AS text[])) AND field_name = 'aliases' AND active_key = 'active'`), ids, ids)
	if err != nil {
		return nil, fmt.Errorf("read performer names and links: %w", err)
	}
	for claims.Next() {
		var entityID, field, value, provider string
		var latest bool
		if err := claims.Scan(&entityID, &field, &value, &provider, &latest); err != nil {
			_ = claims.Close()
			return nil, err
		}
		profile := profiles[entityID]
		switch field {
		case "name":
			var name string
			if latest && IsStashDBNamespace(provider) && json.Unmarshal([]byte(value), &name) == nil {
				if key := namekey.Key(name); key != "" {
					profile.stashNames[key] = true
				}
			}
		case "aliases":
			for _, name := range decodeAKAs(value) {
				if key := namekey.Key(name); key != "" {
					profile.keys[key] = true
					if latest && IsStashDBNamespace(provider) {
						profile.stashAliases[key] = true
					}
				}
			}
		case "disambiguation":
			var text string
			if json.Unmarshal([]byte(value), &text) == nil && strings.TrimSpace(text) != "" {
				profile.disambiguations = append(profile.disambiguations, strings.TrimSpace(text))
				profiles[entityID] = profile
			}
		case "urls":
			links := decodeProfileURLs(value)
			if latest && IsStashDBNamespace(provider) {
				profile.stashTMDBID = stashTMDBPerson(links)
				profiles[entityID] = profile
			}
			for _, link := range links {
				if normalized := normalizeProfileURL(link); normalized != "" {
					profile.urls[normalized] = true
				}
			}
		}
	}
	if err := claims.Close(); err != nil {
		return nil, err
	}
	gender, genderArgs := database.resolvedEntityFieldSQL("catalog_entities", "gender")
	birth, birthArgs := database.resolvedEntityFieldSQL("catalog_entities", "birth_date")
	country, countryArgs := database.resolvedEntityFieldSQL("catalog_entities", "country")
	args := append(append(append(append([]any{}, genderArgs...), birthArgs...), countryArgs...), ids)
	fields, err := tx.QueryContext(ctx, database.bind(`SELECT id, `+gender+`, `+birth+`, `+country+`,
		(SELECT COUNT(*) FROM scene_entity_relationships rel WHERE rel.entity_id = catalog_entities.id),
		(SELECT COUNT(*) FROM relational_metadata_claims claim WHERE claim.entity_id = catalog_entities.id)
		FROM catalog_entities WHERE id = ANY(CAST(? AS text[]))`), args...)
	if err != nil {
		return nil, fmt.Errorf("read performer gender and birth date: %w", err)
	}
	defer fields.Close()
	for fields.Next() {
		var entityID, genderJSON, birthJSON, countryJSON string
		var scenes, claimCount int64
		if err := fields.Scan(&entityID, &genderJSON, &birthJSON, &countryJSON, &scenes, &claimCount); err != nil {
			return nil, fmt.Errorf("read performer gender and birth date: %w", err)
		}
		profile := profiles[entityID]
		profile.scenes, profile.claims = scenes, claimCount
		var text string
		if json.Unmarshal([]byte(genderJSON), &text) == nil {
			profile.gender = strings.ToUpper(strings.TrimSpace(text))
		}
		text = ""
		if json.Unmarshal([]byte(birthJSON), &text) == nil {
			profile.birthDate = strings.TrimSpace(text)
		}
		text = ""
		if json.Unmarshal([]byte(countryJSON), &text) == nil {
			profile.country = strings.ToUpper(strings.TrimSpace(text))
		}
		profiles[entityID] = profile
	}
	return profiles, fields.Err()
}

// decodeProfileURLs reads a urls claim: a list of {"url": ...} objects or of strings.
func decodeProfileURLs(value string) []string {
	var objects []struct {
		URL string `json:"url"`
	}
	if json.Unmarshal([]byte(value), &objects) == nil {
		links := make([]string, 0, len(objects))
		for _, object := range objects {
			links = append(links, object.URL)
		}
		return links
	}
	var links []string
	_ = json.Unmarshal([]byte(value), &links)
	return links
}

// normalizeProfileURL keys a profile link so the same page compares equal however it was
// written: no scheme, a lower-case host without www., the path without a trailing slash, and the
// query.
func normalizeProfileURL(link string) string {
	parsed, err := url.Parse(strings.TrimSpace(link))
	if err != nil || parsed.Host == "" {
		return ""
	}
	host := strings.TrimPrefix(strings.ToLower(parsed.Hostname()), "www.")
	normalized := host + strings.TrimRight(parsed.EscapedPath(), "/")
	if parsed.RawQuery != "" {
		normalized += "?" + parsed.RawQuery
	}
	return normalized
}

// performerIdentityCandidatesTx lists the library's other performers whose name, or an alias,
// keys equal to one of the profile's keys, in a collation-independent order.
func (database *Database) performerIdentityCandidatesTx(ctx context.Context, tx *sql.Tx, profile performerProfile,
	after string) ([]string, error) {
	if len(profile.keys) == 0 {
		return nil, nil
	}
	keys := slices.Sorted(func(yield func(string) bool) {
		for key := range profile.keys {
			if !yield(key) {
				return
			}
		}
	})
	if len(keys) > 200 {
		keys = keys[:200]
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(keys)), ",")
	args := []any{profile.entity.LibraryID, CatalogEntityPerformer, profile.entity.ID}
	for range 2 {
		for _, key := range keys {
			args = append(args, key)
		}
	}
	args = append(args, profile.entity.LibraryID, CatalogEntityPerformer, profile.entity.ID)
	for _, key := range keys {
		args = append(args, key)
	}
	// A credited stage name may share no name keys with the linked TMDB person.
	// Use the existing library-scoped alias index; never scan profile URLs.
	linkQuery := ""
	if profile.stashTMDBID != "" && profile.holdsStashDBID() && len(profile.namespaces[tmdbPersonNamespace]) == 0 {
		linkQuery = ` UNION SELECT entity.id FROM catalog_entity_aliases alias
			JOIN catalog_entities entity ON entity.id = alias.entity_id
			WHERE alias.library_id = ? AND alias.namespace = ? AND alias.external_id = ?
			AND entity.kind = ? AND entity.id <> ?`
		args = append(args, profile.entity.LibraryID, tmdbPersonNamespace, profile.stashTMDBID, CatalogEntityPerformer, profile.entity.ID)
	}
	args = append(args, after, performerIdentityCandidateLimit)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id FROM (
		SELECT entity.id FROM catalog_entities entity
		WHERE entity.library_id = ? AND entity.kind = ? AND entity.id <> ? AND (entity.match_key IN (`+placeholders+`)
			OR EXISTS (SELECT 1 FROM metadata_overrides override
				JOIN metadata_override_match_keys keyed ON keyed.override_id = override.id
				WHERE override.entity_id = entity.id AND override.active_key = 'active' AND keyed.match_key IN (`+placeholders+`)))
		UNION
		SELECT entity.id FROM metadata_claim_match_keys keyed
		JOIN relational_metadata_claims claim ON claim.id = keyed.claim_id
		JOIN catalog_entities entity ON entity.id = claim.entity_id
		WHERE entity.library_id = ? AND entity.kind = ? AND entity.id <> ? AND keyed.match_key IN (`+placeholders+`)
	`+linkQuery+`) candidates WHERE id > ? COLLATE "C" ORDER BY id COLLATE "C" LIMIT ?`), args...)
	if err != nil {
		return nil, fmt.Errorf("find performer identity candidates: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// performerIdentityVerdictTx applies the rule to one pair whose name keys intersect.
func (database *Database) performerIdentityVerdictTx(ctx context.Context, tx *sql.Tx, first, second performerProfile) (performerIdentityVerdict, error) {
	evidence := performerIdentityEvidence{Rule: "cross_provider_performer/1",
		LocalEntityIDs: []string{first.entity.ID, second.entity.ID}, NameKeys: []string{},
		Corroborations: []string{}, Contradictions: []string{},
		Entities: []performerIdentityEntityRef{first.reference(), second.reference()}}
	for key := range first.keys {
		if second.keys[key] {
			evidence.NameKeys = append(evidence.NameKeys, key)
		}
	}
	slices.Sort(evidence.NameKeys)
	skip := func(reason string) (performerIdentityVerdict, error) {
		return performerIdentityVerdict{outcome: "skip", reason: reason, evidence: evidence}, nil
	}
	if len(first.namespaces) == 0 || len(second.namespaces) == 0 {
		return skip(PerformerIdentityNoProvider)
	}
	separated, err := database.performerPairSeparatedTx(ctx, tx, first.entity.ID, second.entity.ID)
	if err != nil {
		return performerIdentityVerdict{}, err
	}
	if separated {
		return skip(PerformerIdentityOperatorSeparated)
	}
	var shared int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_entity_relationships first_link
		JOIN scene_entity_relationships second_link ON second_link.scene_id = first_link.scene_id
		WHERE first_link.entity_id = ? AND second_link.entity_id = ?`), first.entity.ID, second.entity.ID).Scan(&shared); err != nil {
		return performerIdentityVerdict{}, fmt.Errorf("count shared scenes: %w", err)
	}
	if shared > 0 {
		evidence.Corroborations = append(evidence.Corroborations, performerIdentitySharedScene)
	}
	if links, profiles := performerProfileLinks(first, second); links || profiles {
		if links {
			evidence.Corroborations = append(evidence.Corroborations, performerIdentityLinksOtherRecord)
		}
		if profiles {
			evidence.Corroborations = append(evidence.Corroborations, performerIdentitySharedProfile)
		}
	}
	evidence.Contradictions = append(evidence.Contradictions, performerContradictions(first, second)...)
	// Even a shared scene or an upstream StashDB redirect cannot decide
	// which of two different TMDB people belongs on the merged record.
	if slices.Contains(evidence.Contradictions, performerIdentityTMDBPeopleDiffer) {
		return performerIdentityVerdict{outcome: "propose", evidence: evidence}, nil
	}
	corroborated, contradicted := len(evidence.Corroborations) > 0, len(evidence.Contradictions) > 0
	// Upstream decides StashDB identity (2026-11-19): two records that both hold StashDB IDs
	// are one person only when StashDB's own word joins the IDs (a redirect, or its record listing
	// both), and then they merge as an upstream join. Otherwise nothing here joins them: a pair
	// something else corroborates is proposed for an administrator, and merging it is refused until
	// StashDB joins them; a bare name match is StashDB's two people and is skipped. ThePornDB and the
	// other providers list one person more than once, so their IDs follow the rule below.
	if first.holdsStashDBID() && second.holdsStashDBID() {
		err := database.checkPerformerProviderIDsTx(ctx, tx, first.entity.LibraryID, []string{first.entity.ID, second.entity.ID}, nil, nil)
		var conflict *PerformerProviderIDsError
		switch {
		case err == nil:
			evidence.Corroborations = append(evidence.Corroborations, performerIdentityStashDBJoined)
			return performerIdentityVerdict{outcome: "merge", evidence: evidence}, nil
		case !errors.As(err, &conflict):
			return performerIdentityVerdict{}, err
		case !corroborated:
			return skip(PerformerIdentitySameProvider)
		}
		evidence.StashDBPeople = conflict.IDs
		evidence.Contradictions = append(evidence.Contradictions, performerIdentityStashDBPeopleDiffer)
		return performerIdentityVerdict{outcome: "propose", evidence: evidence}, nil
	}
	switch {
	case len(evidence.NameKeys) == 0 && (first.linksTMDBPerson(second) || second.linksTMDBPerson(first)):
		return performerIdentityVerdict{outcome: "propose", evidence: evidence}, nil
	case corroborated && !contradicted:
		// One record may still hold several StashDB people (a split the evidence left tied): the
		// merge would be refused, so the pair is proposed instead (production estimate, review
		// round 4: the refusal stopped the backfill).
		err := database.checkPerformerProviderIDsTx(ctx, tx, first.entity.LibraryID, []string{first.entity.ID, second.entity.ID}, nil, nil)
		var conflict *PerformerProviderIDsError
		switch {
		case err == nil:
			return performerIdentityVerdict{outcome: "merge", evidence: evidence}, nil
		case !errors.As(err, &conflict):
			return performerIdentityVerdict{}, err
		}
		evidence.StashDBPeople = conflict.IDs
		evidence.Contradictions = append(evidence.Contradictions, performerIdentityStashDBPeopleDiffer)
		return performerIdentityVerdict{outcome: "propose", evidence: evidence}, nil
	case !corroborated && contradicted:
		return skip(PerformerIdentityContradicted)
	default:
		return performerIdentityVerdict{outcome: "propose", evidence: evidence}, nil
	}
}

// performerContradictions are what two records disagree on, so a match between them is proposed,
// never merged: different known genders, birth dates more than a day apart, countries, or
// disambiguations sharing no word, whatever the name's length (two ThePornDB
// "Alpha Person" records from the US and Australia with a shared scene merged, as only one-word
// names were checked).
func performerContradictions(first, second performerProfile) []string {
	contradictions := []string{}
	if tmdbPeopleDiffer(first, second) {
		contradictions = append(contradictions, performerIdentityTMDBPeopleDiffer)
	}
	if performerGendersDiffer(first.gender, second.gender) {
		contradictions = append(contradictions, performerIdentityGenderDiffers)
	}
	if birthDatesDiffer(first.birthDate, second.birthDate) {
		contradictions = append(contradictions, performerIdentityBirthDateDiffers)
	}
	if first.country != "" && second.country != "" && first.country != second.country {
		contradictions = append(contradictions, performerIdentityCountryDiffers)
	}
	if disambiguationsConflict(first.disambiguations, second.disambiguations) {
		contradictions = append(contradictions, performerIdentityDisambiguationDiffers)
	}
	return contradictions
}

func performerGendersDiffer(first, second string) bool {
	return first != "" && second != "" && first != second
}

// holdsStashDBID reports whether the performer holds a StashDB ID, under either spelling.
func (profile performerProfile) holdsStashDBID() bool {
	for namespace := range profile.namespaces {
		if IsStashDBNamespace(namespace) {
			return true
		}
	}
	return false
}

func (profile performerProfile) reference() performerIdentityEntityRef {
	namespaces := make([]string, 0, len(profile.namespaces))
	for namespace := range profile.namespaces {
		namespaces = append(namespaces, namespace)
	}
	slices.Sort(namespaces)
	return performerIdentityEntityRef{ID: profile.entity.ID, Name: profile.entity.Name, Namespaces: namespaces}
}

// performerProfileLinks reports whether either record links the other's provider record (a
// shared page on one of their providers' sites, or a link naming the other's provider ID), and
// whether both link the same page elsewhere (a third-party profile such as IAFD).
func performerProfileLinks(first, second performerProfile) (linksOther, sharedProfile bool) {
	linksOther = first.linksTMDBPerson(second) || second.linksTMDBPerson(first)
	for link := range first.urls {
		if !second.urls[link] {
			continue
		}
		host, _, _ := strings.Cut(link, "/")
		providerHost := func(host string) bool { return namespaceHost(first, host) || namespaceHost(second, host) }
		// Only one performer's page on a site Core knows corroborates (see performerPageSites):
		// any shared URL counted once, a lookalike of a provider's site too, and then any page of a
		// known site, its homepage included.
		page, shared := performerPageOf(link, providerHost)
		switch {
		case !page:
		case providerHost(host):
			linksOther = true
		case shared:
			sharedProfile = true
		}
	}
	for _, pair := range [][2]performerProfile{{first, second}, {second, first}} {
		for link := range pair[0].urls {
			for namespace, ids := range pair[1].namespaces {
				for _, id := range ids {
					if linkNamesProviderID(link, namespace, id) {
						linksOther = true
					}
				}
			}
		}
	}
	return linksOther, sharedProfile
}

// linkNamesProviderID reports whether a normalized link (host, path, query) is the provider's page
// of id: its host is the namespace's provider site, and id is a whole path segment or a whole query
// value of it (any URL merely containing an ID counted as a link).
func linkNamesProviderID(link, namespace, id string) bool {
	id = strings.TrimSpace(id)
	host, rest, _ := strings.Cut(link, "/")
	if id == "" || !namespaceMatchesHost(namespace, host) {
		return false
	}
	if page, _ := performerPageOf(link, func(host string) bool { return namespaceMatchesHost(namespace, host) }); !page {
		return false
	}
	path, query, _ := strings.Cut(rest, "?")
	for _, segment := range strings.Split(path, "/") {
		if decoded, err := url.PathUnescape(segment); err == nil && strings.EqualFold(decoded, id) {
			return true
		}
	}
	values, err := url.ParseQuery(query)
	if err != nil {
		return false
	}
	for _, list := range values {
		for _, value := range list {
			if strings.EqualFold(strings.TrimSpace(value), id) {
				return true
			}
		}
	}
	return false
}

// namespaceHost reports whether host is the site of one of the profile's provider namespaces:
// "theporndb.net" for "theporndb", "stashdb.org" for "stashdb" or a stash-box:stashdb.org alias.
func namespaceHost(profile performerProfile, host string) bool {
	for namespace := range profile.namespaces {
		if namespaceMatchesHost(namespace, host) {
			return true
		}
	}
	return false
}

// namespaceMatchesHost reports whether host is the site of a provider namespace: "theporndb.net"
// for "theporndb", "stashdb.org" for "stashdb" or a stash-box:stashdb.org alias, the endpoint host of
// any other stash-box namespace. The whole host must be the site or one of its subdomains: a
// lookalike ("stashdb.example.invalid", "theporndb.example") is not the provider's site and never
// corroborates.
func namespaceMatchesHost(namespace, host string) bool {
	host = strings.TrimSuffix(strings.ToLower(strings.TrimSpace(host)), ".")
	site := providerSiteHost(namespace)
	if host == "" || site == "" {
		return false
	}
	return host == site || strings.HasSuffix(host, "."+site)
}

// providerProfileSites are the sites of the providers whose performer pages records link, by
// PerformerIDProvider key. Stash-box namespaces carry their own endpoint host.
var providerProfileSites = map[string]string{
	"stashdb":   "stashdb.org",
	"theporndb": "theporndb.net",
	"fansdb":    "fansdb.cc",
	"babepedia": "babepedia.com",
	"boobpedia": "boobpedia.com",
	"iafd":      "iafd.com",
	"javdb":     "javdb.com",
}

// providerSiteHost is a provider namespace's site host, or "" when Core does not know it.
func providerSiteHost(namespace string) string {
	provider := PerformerIDProvider(strings.ToLower(strings.TrimSpace(namespace)))
	if site, known := providerProfileSites[provider]; known {
		return site
	}
	if host, found := strings.CutPrefix(provider, "stash-box:"); found && strings.Contains(host, ".") {
		return host
	}
	return ""
}

// disambiguationsConflict reports whether two records' disambiguations name different people:
// both have one, and they share no form (disambiguationForms). "Pebble Society, 2017" agrees with
// "Brunette, c2017-2020, PebbleSociety" and "Gals Out West" with "GalsOutWest"; "Girls Out
// West" does not with "Brunette, UK, 2012" or with "West Coast, 2019" (one shared word is not a
// shared phrase), and "West" never matches inside "Western".
func disambiguationsConflict(first, second []string) bool {
	if len(first) == 0 || len(second) == 0 {
		return false
	}
	return !disambiguationsShareAWord(first, second)
}

// disambiguationsShareAWord reports whether two sets of disambiguations share a form.
func disambiguationsShareAWord(first, second []string) bool {
	forms := map[string]bool{}
	for _, text := range first {
		for _, form := range disambiguationForms(text) {
			forms[form] = true
		}
	}
	for _, text := range second {
		for _, form := range disambiguationForms(text) {
			if forms[form] {
				return true
			}
		}
	}
	return false
}

// disambiguationForms are the comparable forms of one disambiguation, collapsed the same way on
// every side: each of its parts (split at commas, semicolons, slashes, bars and brackets) whole,
// and each run of two or more consecutive words within a part, lower case without spaces or
// punctuation ("Pebble Society" and "PebbleSociety" are both "pebblesociety"). A form needs
// four letters, so years and single letters never match; a single word counts only as a whole part.
func disambiguationForms(text string) []string {
	forms := []string{}
	add := func(words []string) {
		form := strings.Join(words, "")
		letters := 0
		for _, r := range form {
			if unicode.IsLetter(r) {
				letters++
			}
		}
		if letters >= 4 && !slices.Contains(forms, form) {
			forms = append(forms, form)
		}
	}
	for _, part := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool { return strings.ContainsRune(",;/|()[]", r) }) {
		words := strings.FieldsFunc(part, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) })
		if len(words) == 0 {
			continue
		}
		add(words)
		for start := 0; start < len(words); start++ {
			for end := start + 2; end <= len(words); end++ {
				add(words[start:end])
			}
		}
	}
	return forms
}

// birthDatesDiffer reports whether two known birth dates are more than a day apart.
func birthDatesDiffer(first, second string) bool {
	left, leftErr := time.Parse(time.DateOnly, first)
	right, rightErr := time.Parse(time.DateOnly, second)
	if leftErr != nil || rightErr != nil {
		return false
	}
	gap := left.Sub(right)
	if gap < 0 {
		gap = -gap
	}
	return gap > 24*time.Hour
}

// performerIdentitySurvivor chooses which record survives a merge: more scenes, then more claims,
// then the older record (created first, then the lower ID).
func performerIdentitySurvivor(first, second performerProfile) (survivor, source performerProfile) {
	switch {
	case first.scenes != second.scenes:
		if first.scenes > second.scenes {
			return first, second
		}
		return second, first
	case first.claims != second.claims:
		if first.claims > second.claims {
			return first, second
		}
		return second, first
	case !first.entity.CreatedAt.Equal(second.entity.CreatedAt):
		if first.entity.CreatedAt.Before(second.entity.CreatedAt) {
			return first, second
		}
		return second, first
	case first.entity.ID < second.entity.ID:
		return first, second
	default:
		return second, first
	}
}

// performerPairSeparatedTx reports whether an operator said the two are not the same: an unmerge
// of a merge between them, in either direction, or a keep_separate on a Match Review item that
// names both. A decision names the records it was made about and is never rewritten; each of the
// two is read with the records merged into it (unreversed merge events, transitively), so a
// decision about A and B holds for C and B while A is merged into C, and for A and B again after
// the unmerge (the decision was rewritten to C and B, and lost on the unmerge).
func (database *Database) performerPairSeparatedTx(ctx context.Context, tx *sql.Tx, first, second string) (bool, error) {
	return database.performerPairSeparatedForTx(ctx, tx, first, second, true, "")
}

func (database *Database) performerPairSeparatedForTx(ctx context.Context, tx *sql.Tx, first, second string, includeSplits bool, scene string) (bool, error) {
	pair := [2]string{first, second}
	separated, err := database.performerPairsSeparatedTx(ctx, tx, [][2]string{pair}, includeSplits, scene)
	return separated[pair], err
}

// performerDecisionAncestry is one record with the records merged into it, and its review origins:
// the merged records plus the records it was split off by a name-only detachment.
type performerDecisionAncestry struct {
	merged, origins map[string]bool
}

// performerPairsSeparatedTx is performerPairSeparatedTx for many pairs at once: the ancestry, the
// unmerges, the splits and the keep-separate decisions are each read once for every record the
// pairs name, and each pair is then decided in memory.
func (database *Database) performerPairsSeparatedTx(ctx context.Context, tx *sql.Tx, pairs [][2]string,
	includeSplits bool, scene string) (map[[2]string]bool, error) {
	result := make(map[[2]string]bool, len(pairs))
	if len(pairs) == 0 {
		return result, nil
	}
	roots := map[string]bool{}
	for _, pair := range pairs {
		roots[pair[0]], roots[pair[1]] = true, true
	}
	// Name-only splits carry explicit decisions about the original performer
	// forward without treating the original as a merged record.
	rows, err := tx.QueryContext(ctx, database.bind(`WITH RECURSIVE absorbed(root, id, via_detach) AS (
		SELECT CAST(seed.root AS VARCHAR(36)), CAST(seed.root AS VARCHAR(36)), FALSE
		FROM unnest(CAST(? AS text[])) AS seed(root)
		UNION SELECT absorbed.root, parent.id, absorbed.via_detach OR parent.is_detach FROM absorbed
		CROSS JOIN LATERAL (
			SELECT merge.source_id, FALSE FROM catalog_entity_merge_events merge
			WHERE merge.destination_id = absorbed.id AND merge.reversed_at = ''
			UNION ALL
			SELECT split.entity_id, TRUE FROM catalog_entity_split_events split
			WHERE split.new_entity_id = absorbed.id AND split.reversed_at = '' AND split.reason = ?
		) parent(id, is_detach))
		SELECT root, id, via_detach FROM absorbed`), slices.Sorted(maps.Keys(roots)), performerNameOnlySplitReason)
	if err != nil {
		return nil, fmt.Errorf("read performer decision ancestry: %w", err)
	}
	ancestry := make(map[string]performerDecisionAncestry, len(roots))
	for root := range roots {
		ancestry[root] = performerDecisionAncestry{merged: map[string]bool{}, origins: map[string]bool{}}
	}
	allMerged, allOrigins := map[string]bool{}, map[string]bool{}
	for rows.Next() {
		var root, absorbed string
		var viaDetach bool
		if err := rows.Scan(&root, &absorbed, &viaDetach); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if !viaDetach {
			ancestry[root].merged[absorbed], allMerged[absorbed] = true, true
		}
		ancestry[root].origins[absorbed], allOrigins[absorbed] = true, true
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	merged, origins := slices.Sorted(maps.Keys(allMerged)), slices.Sorted(maps.Keys(allOrigins))

	// Each row is indexed under every record it names, so a pair looks only at its own records.
	unmerges := map[string][][2]string{}
	rows, err = tx.QueryContext(ctx, database.bind(`SELECT destination_id, source_id FROM catalog_entity_merge_events
		WHERE reversed_at <> '' AND destination_id = ANY(CAST(? AS text[])) AND source_id = ANY(CAST(? AS text[]))`),
		origins, origins)
	if err != nil {
		return nil, fmt.Errorf("read performer unmerges: %w", err)
	}
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			_ = rows.Close()
			return nil, err
		}
		unmerges[row[0]] = append(unmerges[row[0]], row)
		unmerges[row[1]] = append(unmerges[row[1]], row)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	// A split said the two are different people, including siblings split out of one record.
	// Re-homes may correct past StashDB split assignments. A reviewed name-only detachment
	// specifically decided the non-StashDB placement, so it still protects against a re-home.
	query := `SELECT entity_id, new_entity_id FROM catalog_entity_split_events
		WHERE reversed_at = '' AND (entity_id = ANY(CAST(? AS text[])) OR new_entity_id = ANY(CAST(? AS text[])))`
	splitArgs := []any{merged, merged}
	if !includeSplits {
		query += ` AND reason = ?`
		splitArgs = append(splitArgs, performerNameOnlySplitReason)
	}
	if scene != "" {
		query += ` AND (jsonb_exists(snapshot_json::jsonb -> 'sharedScenes', ?)
			OR jsonb_exists(snapshot_json::jsonb -> 'movedScenes', ?)
			OR snapshot_json::jsonb -> 'originalCredits' @> jsonb_build_array(jsonb_build_object('sceneId', CAST(? AS text))))`
		splitArgs = append(splitArgs, scene, scene, scene)
	}
	rows, err = tx.QueryContext(ctx, database.bind(query), splitArgs...)
	if err != nil {
		return nil, fmt.Errorf("read performer splits: %w", err)
	}
	splits, made := map[string][][2]string{}, map[string][]string{}
	for rows.Next() {
		var row [2]string
		if err := rows.Scan(&row[0], &row[1]); err != nil {
			_ = rows.Close()
			return nil, err
		}
		splits[row[0]] = append(splits[row[0]], row)
		splits[row[1]] = append(splits[row[1]], row)
		made[row[0]] = append(made[row[0]], row[1])
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	type decision struct {
		entityID string
		ids      []string
	}
	decisions := map[string][]decision{}
	// A rejected TMDB person may now own a separate cast record. Merging
	// the two would silently restore the link the operator removed.
	rows, err = tx.QueryContext(ctx, database.bind(`SELECT entity_id, evidence_json, '' FROM metadata_provider_match_candidates
		WHERE match_kind IN (?, ?) AND review_status = ? AND entity_id = ANY(CAST(? AS text[]))
		UNION ALL SELECT rejected.entity_id, '', a.entity_id FROM (`+tmdbRejectedPeopleSQL()+`) rejected
		JOIN catalog_entity_aliases a ON a.library_id=rejected.library_id AND a.external_id=rejected.external_id
		WHERE a.entity_id=ANY(CAST(? AS text[])) AND `+tmdbPersonAliasSQL("a")),
		MetadataMatchKindEntityMerge, MetadataMatchKindPerformerIdentity, MetadataMatchKeepSeparate, origins, origins, merged)
	if err != nil {
		return nil, fmt.Errorf("read performer keep-separate decisions: %w", err)
	}
	for rows.Next() {
		var entityID, encoded, rejectedOwner string
		if err := rows.Scan(&entityID, &encoded, &rejectedOwner); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if rejectedOwner != "" {
			decisions[entityID] = append(decisions[entityID], decision{entityID, []string{entityID, rejectedOwner}})
			continue
		}
		var evidence struct {
			LocalEntityIDs []string `json:"localEntityIds"`
		}
		if json.Unmarshal([]byte(encoded), &evidence) == nil {
			decisions[entityID] = append(decisions[entityID], decision{entityID, evidence.LocalEntityIDs})
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	for _, pair := range pairs {
		if _, done := result[pair]; done {
			continue
		}
		first, second := ancestry[pair[0]], ancestry[pair[1]]
		names := func(ids []string) bool {
			return slices.ContainsFunc(ids, func(id string) bool { return first.merged[id] }) &&
				slices.ContainsFunc(ids, func(id string) bool { return second.merged[id] })
		}
		reviewNames := func(ids []string) bool {
			return slices.ContainsFunc(ids, func(id string) bool {
				return first.origins[id] && slices.ContainsFunc(ids, func(other string) bool {
					return other != id && second.origins[other]
				})
			})
		}
		separated := false
		// An unmerge of a merge between them, in either direction.
		for id := range first.origins {
			if slices.ContainsFunc(unmerges[id], func(row [2]string) bool { return reviewNames(row[:]) }) {
				separated = true
				break
			}
		}
		// A split between them, or two siblings split out of one record.
		for id := range first.merged {
			if separated {
				break
			}
			separated = slices.ContainsFunc(splits[id], func(row [2]string) bool {
				return names(row[:]) || (row[1] == id && names(made[row[0]]))
			})
		}
		// A keep_separate on an item made about either record that names both.
		for _, side := range []map[string]bool{first.origins, second.origins} {
			for id := range side {
				if separated {
					break
				}
				separated = slices.ContainsFunc(decisions[id], func(row decision) bool { return reviewNames(row.ids) })
			}
		}
		result[pair] = separated
	}
	return result, nil
}

// proposePerformerIdentityTx records, or refreshes, the pair's performer_identity Match Review item
// on its lower-ID record, under the first of that record's providers configured in the library (or
// the other record's). An operator's keep_separate stays.
func (database *Database) proposePerformerIdentityTx(ctx context.Context, tx *sql.Tx, first, second performerProfile,
	evidence performerIdentityEvidence, now time.Time) error {
	return database.proposePerformerIdentitiesTx(ctx, tx, []performerIdentityProposal{{first, second, evidence}}, now)
}

// performerIdentityProposal is one pair for proposePerformerIdentitiesTx.
type performerIdentityProposal struct {
	first, second performerProfile
	evidence      performerIdentityEvidence
}

// proposePerformerIdentitiesTx is proposePerformerIdentityTx for many pairs, in order, with the
// providers, the existing items and the new items each read or written in one statement.
func (database *Database) proposePerformerIdentitiesTx(ctx context.Context, tx *sql.Tx, proposals []performerIdentityProposal,
	now time.Time) error {
	if len(proposals) == 0 {
		return nil
	}
	libraries := map[string]bool{}
	for _, proposal := range proposals {
		libraries[proposal.first.entity.LibraryID], libraries[proposal.second.entity.LibraryID] = true, true
	}
	providers, err := database.performerReviewProvidersTx(ctx, tx, slices.Sorted(maps.Keys(libraries)))
	if err != nil {
		return err
	}
	type item struct {
		providerID, entityID, externalID string
	}
	type write struct {
		item
		id, status, libraryID, name, evidence, rule, storedEvidence string
		stored, insert                                              bool
	}
	writes := map[item]*write{}
	order := []*write{}
	for _, proposal := range proposals {
		first, second := proposal.first, proposal.second
		// One item per pair, on its lower-ID record, whichever record the check started from.
		if second.entity.ID < first.entity.ID {
			first, second = second, first
		}
		providerID := providers.forProfile(first)
		if providerID == "" {
			if providerID = providers.forProfile(second); providerID == "" {
				continue
			}
		}
		encoded, err := json.Marshal(proposal.evidence)
		if err != nil {
			return fmt.Errorf("encode performer identity proposal: %w", err)
		}
		key := item{providerID, first.entity.ID, MetadataMatchKindPerformerIdentity + ":" + second.entity.ID}
		if existing := writes[key]; existing != nil {
			// A later proposal of the same pair refreshes it as a second call would, and keeps
			// the split event IDs either carried.
			events, _ := nameOnlySplitEvents(existing.evidence)
			if proposal.evidence.Rule == performerRehomeRule || existing.rule != performerRehomeRule {
				existing.name, existing.evidence, existing.rule = second.entity.Name, string(encoded), proposal.evidence.Rule
			}
			existing.evidence = unionNameOnlySplitEvents(existing.evidence, append(events, proposal.evidence.SplitEventIDs...))
			continue
		}
		next := &write{item: key, status: MetadataMatchPending, libraryID: first.entity.LibraryID, name: second.entity.Name,
			evidence: string(encoded), rule: proposal.evidence.Rule}
		writes[key] = next
		order = append(order, next)
	}
	if len(order) == 0 {
		return nil
	}
	providerIDs, entityIDs, externalIDs := make([]string, len(order)), make([]string, len(order)), make([]string, len(order))
	for index, next := range order {
		providerIDs[index], entityIDs[index], externalIDs[index] = next.providerID, next.entityID, next.externalID
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT candidate.id, candidate.review_status, candidate.provider_id,
		candidate.entity_id, candidate.external_id, candidate.evidence_json FROM metadata_provider_match_candidates candidate
		JOIN unnest(CAST(? AS text[]), CAST(? AS text[]), CAST(? AS text[])) AS wanted(provider_id, entity_id, external_id)
		ON candidate.provider_id = wanted.provider_id AND candidate.entity_id = wanted.entity_id
		AND candidate.external_id = wanted.external_id
		ORDER BY candidate.id`+database.metadataMatchWriteLock()+` OF candidate`), providerIDs, entityIDs, externalIDs)
	if err != nil {
		return fmt.Errorf("find performer identity proposal: %w", err)
	}
	for rows.Next() {
		var id, status, stored string
		var key item
		if err := rows.Scan(&id, &status, &key.providerID, &key.entityID, &key.externalID, &stored); err != nil {
			_ = rows.Close()
			return fmt.Errorf("find performer identity proposal: %w", err)
		}
		if existing := writes[key]; existing != nil {
			existing.id, existing.status, existing.stored, existing.storedEvidence = id, status, true, stored
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("find performer identity proposal: %w", err)
	}
	var ids, insertProviders, libraryIDs, insertEntities, insertExternals, names, evidence []string
	for _, next := range order {
		if !next.stored {
			id, err := newUUIDv7()
			if err != nil {
				return err
			}
			ids, insertProviders, libraryIDs = append(ids, id), append(insertProviders, next.providerID), append(libraryIDs, next.libraryID)
			insertEntities, insertExternals = append(insertEntities, next.entityID), append(insertExternals, next.externalID)
			names, evidence = append(names, next.name), append(evidence, next.evidence)
			continue
		}
		if next.status == MetadataMatchMatched && next.rule == performerRehomeRule && rehomeEvidenceHasUndone(next.evidence) {
			// A settled provider ID move a later undo leaves with an ID not on its destination is
			// pending again with the undone move, for Move ID; it is never left settled without it.
			storedEvents, _ := nameOnlySplitEvents(next.storedEvidence)
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
				reviewed_by = '', reviewed_at = NULL, display_name = ?, evidence_json = ?, observed_at = ?, updated_at = ?
				WHERE id = ?`), MetadataMatchPending, next.name, unionNameOnlySplitEvents(next.evidence, storedEvents),
				formatTime(now), formatTime(now), next.id); err != nil {
				return fmt.Errorf("refresh performer identity proposal: %w", err)
			}
			continue
		}
		if next.status != MetadataMatchPending {
			continue
		}
		// A refresh keeps the split event IDs the stored item carries: a name-only split's hold on
		// the pair stays until an administrator decides it or the split is undone (// a provider ID move proposed again replaced a held item's evidence, and a later check merged
		// the pair).
		storedEvents, storedPure := nameOnlySplitEvents(next.storedEvidence)
		newEvents, newPure := nameOnlySplitEvents(next.evidence)
		var storedRule struct {
			Rule string `json:"rule"`
		}
		_ = json.Unmarshal([]byte(next.storedEvidence), &storedRule)
		if (next.rule != performerRehomeRule && storedRule.Rule == performerRehomeRule) || (newPure && !storedPure) {
			// A provider ID move is refreshed only by another, and a richer proposal is not
			// replaced by a name-only suggestion; the proposal's split IDs still join it.
			if len(newEvents) == 0 {
				continue
			}
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET evidence_json = ?,
				updated_at = ? WHERE id = ?`), unionNameOnlySplitEvents(next.storedEvidence, newEvents), formatTime(now), next.id); err != nil {
				return fmt.Errorf("refresh performer identity proposal: %w", err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET display_name = ?,
			evidence_json = ?, observed_at = ?, updated_at = ? WHERE id = ?`), next.name,
			unionNameOnlySplitEvents(next.evidence, storedEvents), formatTime(now), formatTime(now), next.id); err != nil {
			return fmt.Errorf("refresh performer identity proposal: %w", err)
		}
	}
	if len(ids) == 0 {
		return nil
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_match_candidates
		(id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,review_status,
		available,reviewed_by,observed_at,reviewed_at,updated_at,match_kind)
		SELECT item.id, item.provider_id, item.library_id, item.entity_id, ?, item.external_id, item.display_name, item.evidence_json,
			?, TRUE, '', ?, NULL, ?, ?
		FROM unnest(CAST(? AS text[]), CAST(? AS text[]), CAST(? AS text[]), CAST(? AS text[]), CAST(? AS text[]),
			CAST(? AS text[]), CAST(? AS text[])) AS item(id, provider_id, library_id, entity_id, external_id, display_name, evidence_json)`),
		string(CatalogEntityPerformer), MetadataMatchPending, formatTime(now), formatTime(now), MetadataMatchKindPerformerIdentity,
		ids, insertProviders, libraryIDs, insertEntities, insertExternals, names, evidence); err != nil {
		return fmt.Errorf("record performer identity proposal: %w", err)
	}
	return nil
}

// rehomeEvidenceHasUndone reports whether a provider ID move's evidence proposes a move an
// administrator undid before (performerRehomeUndone).
func rehomeEvidenceHasUndone(encoded string) bool {
	var evidence performerIdentityEvidence
	if json.Unmarshal([]byte(encoded), &evidence) != nil {
		return false
	}
	return slices.ContainsFunc(evidence.Rehomes, func(move PerformerIdentityCorrection) bool { return move.Undone })
}

// performerReviewProviderTx finds the configured provider behind one of the profile's alias
// namespaces, in namespace order.
func (database *Database) performerReviewProviderTx(ctx context.Context, tx *sql.Tx, profile performerProfile) (string, error) {
	providers, err := database.performerReviewProvidersTx(ctx, tx, []string{profile.entity.LibraryID})
	if err != nil {
		return "", err
	}
	return providers.forProfile(profile), nil
}

// performerReviewProviders are each library's configured metadata providers, by key.
type performerReviewProviders map[string]map[string][]string // library -> provider key -> IDs in "C" order

func (database *Database) performerReviewProvidersTx(ctx context.Context, tx *sql.Tx, libraries []string) (performerReviewProviders, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT library_id, provider_key, id FROM metadata_providers
		WHERE library_id = ANY(CAST(? AS text[])) ORDER BY id COLLATE "C"`), libraries)
	if err != nil {
		return nil, fmt.Errorf("find performer review provider: %w", err)
	}
	defer rows.Close()
	providers := performerReviewProviders{}
	for rows.Next() {
		var library, key, id string
		if err := rows.Scan(&library, &key, &id); err != nil {
			return nil, fmt.Errorf("find performer review provider: %w", err)
		}
		if providers[library] == nil {
			providers[library] = map[string][]string{}
		}
		providers[library][key] = append(providers[library][key], id)
	}
	return providers, rows.Err()
}

// forProfile finds the configured provider behind one of the profile's alias namespaces, in
// namespace order: one keyed by the namespace itself first, then one keyed by its provider.
func (providers performerReviewProviders) forProfile(profile performerProfile) string {
	library := providers[profile.entity.LibraryID]
	for _, namespace := range slices.Sorted(maps.Keys(profile.namespaces)) {
		if ids := library[namespace]; len(ids) > 0 {
			return ids[0]
		}
		if ids := library[strings.TrimSuffix(PerformerIDProvider(namespace), ":person")]; len(ids) > 0 {
			return ids[0]
		}
	}
	return ""
}

// decidePerformerIdentityReviewTx applies an operator's decision on a performer_identity item:
// merge runs the local entity merge, survivor by the rule (stored matched), and keep_separate is
// the permanent "not the same" (stored keep_separate). It returns the stored status.
func (database *Database) decidePerformerIdentityReviewTx(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate,
	decision, entityID, actor string, shown *PerformerProposalShown) (string, error) {
	if entityID != "" {
		return "", ErrMetadataClaimInvalid
	}
	if decision == PerformerProposalMoveID {
		return database.decidePerformerRehomeTx(ctx, tx, item, actor, shown)
	}
	if shown != nil {
		return "", ErrMetadataClaimInvalid
	}
	if decision == MetadataMatchKeepSeparate {
		if err := database.refuseNotSameForStayingIDTx(ctx, tx, item); err != nil {
			return "", err
		}
	}
	if decision != MetadataMatchKeepSeparate && decision != MetadataMatchMerge {
		return "", ErrMetadataClaimInvalid
	}
	if decision == MetadataMatchKeepSeparate && !strings.Contains(string(item.EvidenceJSON), `"rule":"`+performerSplitReviewRule+`"`) {
		return database.settlePerformerIdentityReviewTx(ctx, tx, item, MetadataMatchKeepSeparate, actor)
	}
	var evidence performerIdentityEvidence
	if json.Unmarshal(item.EvidenceJSON, &evidence) != nil {
		return "", ErrMetadataClaimInvalid
	}
	if evidence.Rule == performerSplitReviewRule {
		// One record holding several StashDB people: "not the same person" splits it,
		// the tied IDs staying with the person who keeps it; it cannot be merged with itself.
		if decision != MetadataMatchKeepSeparate || len(evidence.LocalEntityIDs) != 1 {
			return "", ErrMetadataClaimInvalid
		}
		if _, err := database.splitPerformerTx(ctx, tx, evidence.LocalEntityIDs[0], true, time.Now().UTC()); err != nil {
			return "", err
		}
		return database.settlePerformerIdentityReviewTx(ctx, tx, item, MetadataMatchKeepSeparate, actor)
	}
	if len(evidence.LocalEntityIDs) != 2 {
		return "", ErrMetadataClaimInvalid
	}
	// A performer merged away since is followed to its survivor (the item was
	// stale for ever); two that are one already settle the item.
	for index, id := range evidence.LocalEntityIDs {
		resolved, err := database.resolveMergedCatalogEntityTx(ctx, tx, item.LibraryID, id)
		if errors.Is(err, ErrCatalogEntityNotFound) {
			return "", errSceneLinkStale
		}
		if err != nil {
			return "", err
		}
		evidence.LocalEntityIDs[index] = resolved
	}
	if evidence.LocalEntityIDs[0] == evidence.LocalEntityIDs[1] {
		return database.settlePerformerIdentityReviewTx(ctx, tx, item, MetadataMatchMatched, actor)
	}
	first, err := database.performerProfileTx(ctx, tx, evidence.LocalEntityIDs[0])
	if err != nil {
		if errors.Is(err, ErrCatalogEntityNotFound) {
			return "", errSceneLinkStale
		}
		return "", err
	}
	second, err := database.performerProfileTx(ctx, tx, evidence.LocalEntityIDs[1])
	if err != nil {
		if errors.Is(err, ErrCatalogEntityNotFound) {
			return "", errSceneLinkStale
		}
		return "", err
	}
	if evidence.Rule == performerRehomeRule {
		if slices.Contains(evidence.Contradictions, performerIdentityAmbiguousStashDB) {
			return "", ErrPerformerStashDBAmbiguous
		}
		return "", ErrMetadataClaimInvalid
	}
	survivor, source := performerIdentitySurvivor(first, second)
	reason := "review: cross-provider match"
	if actor = strings.TrimSpace(actor); actor != "" && len(reason)+len(actor)+3 <= 120 {
		reason += " (" + actor + ")"
	}
	if err := database.mergeCatalogEntitiesWithEvidenceTx(ctx, tx, survivor.entity.ID, source.entity.ID, reason,
		string(item.EvidenceJSON)); err != nil {
		return "", err
	}
	return database.settlePerformerIdentityReviewTx(ctx, tx, item, MetadataMatchMatched, actor)
}

// settlePerformerIdentityReviewTx stores a performer_identity decision and its provider event.
func (database *Database) settlePerformerIdentityReviewTx(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate,
	status, actor string) (string, error) {
	return database.recordPerformerIdentityReviewTx(ctx, tx, item, status, actor, "", time.Now().UTC())
}

func (database *Database) recordPerformerIdentityReviewTx(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate,
	status, actor, reason string, now time.Time) (string, error) {
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
		reviewed_by = ?, reviewed_at = ?, updated_at = ?, evidence_json = ? WHERE id = ?`), status, actor, formatTime(now), formatTime(now),
		string(item.EvidenceJSON), item.ID); err != nil {
		return "", fmt.Errorf("review performer identity: %w", err)
	}
	detail := map[string]any{"kind": item.Kind, "status": status}
	if reason != "" {
		detail["reason"] = reason
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: item.ProviderID,
		LibraryID: item.LibraryID, EntityID: item.EntityID, Action: "match_reviewed", Actor: actor,
		DetailJSON: mustMetadataJSON(detail), OccurredAt: now}); err != nil {
		return "", err
	}
	return status, nil
}

// ProviderRedirectMergeReason is the merge event reason of a merge a provider's redirect decided.
const ProviderRedirectMergeReason = "automatic: provider merged upstream"

// PerformerIdentityRedirect is a provider redirect followed: the record now also holds the
// surviving ID.
type PerformerIdentityRedirect struct {
	EntityID, Namespace, From, To string
}

// storedProviderRedirect is one redirect a provider stated in the evidence of a claim it made on
// the entity: the ID it fetched (from) answers as the surviving ID (to) in its namespace.
type storedProviderRedirect struct{ namespace, from, to string }

// storedProviderRedirectsTx reads the redirects in the entity's claims on a chain from an ID the
// entity holds: one whose fetched ID the entity holds, and, transitively, one whose fetched ID such
// a redirect names (its claims may state B to C before it holds B). In a stable order.
func (database *Database) storedProviderRedirectsTx(ctx context.Context, tx *sql.Tx, libraryID, entityID string) ([]storedProviderRedirect, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT DISTINCT claim.provider, claim.evidence_json
		FROM relational_metadata_claims claim
		WHERE claim.entity_id = ? AND claim.evidence_json LIKE '%mergedIntoId%'`), entityID)
	if err != nil {
		return nil, fmt.Errorf("read provider redirects: %w", err)
	}
	found := map[storedProviderRedirect]bool{}
	for rows.Next() {
		var namespace, evidence string
		if err := rows.Scan(&namespace, &evidence); err != nil {
			_ = rows.Close()
			return nil, err
		}
		redirect, ok := providerRedirectFromClaims([]ProviderMetadataClaim{{EvidenceJSON: json.RawMessage(evidence)}})
		if ok {
			found[storedProviderRedirect{namespace: canonicalProviderNamespace(namespace), from: redirect.from, to: redirect.to}] = true
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	held := map[storedProviderRedirect]bool{}
	for redirect := range found {
		owner, err := database.providerIDOwnerTx(ctx, tx, libraryID, redirect.namespace, redirect.from)
		if err != nil {
			return nil, err
		}
		held[redirect] = owner == entityID
	}
	redirects := redirectsFromHeldIDs(slices.Collect(maps.Keys(found)), func(redirect storedProviderRedirect) bool { return held[redirect] })
	slices.SortFunc(redirects, func(left, right storedProviderRedirect) int {
		return strings.Compare(left.namespace+"\x00"+left.from+"\x00"+left.to, right.namespace+"\x00"+right.from+"\x00"+right.to)
	})
	return redirects, nil
}

// canonicalProviderNamespace is the one namespace a provider's redirects are keyed by: "stashdb"
// for both StashDB spellings (a Stash import holds its IDs as stash-box:stashdb.org:performer while
// StashDB's claims say stashdb), otherwise the namespace itself (an imported
// record's chains were dropped).
func canonicalProviderNamespace(namespace string) string {
	if IsStashDBNamespace(namespace) {
		return "stashdb"
	}
	return namespace
}

// providerIDOwnerTx resolves a performer's ID across the provider's namespace spellings.
func (database *Database) providerIDOwnerTx(ctx context.Context, tx *sql.Tx, libraryID, namespace, externalID string) (string, error) {
	provider := PerformerIDProvider(namespace)
	namespaces := []string{namespace, provider}
	// Expand the same endpoint aliases recognized by PerformerIDProvider.
	switch provider {
	case "stashdb":
		namespaces = append(namespaces, stashDBImportNamespacePrefix+"performer")
	case "theporndb":
		namespaces = append(namespaces, "stash-box:theporndb.net:performer", "stash-box:theporndb.com:performer")
	default:
		if strings.HasPrefix(provider, "stash-box:") {
			namespaces = append(namespaces, provider+":performer")
		}
	}
	namespaces = sortedUniqueStrings(namespaces)
	args := append([]any{libraryID, externalID, CatalogEntityPerformer}, stringArgs(namespaces)...)
	var owner string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT alias.entity_id FROM catalog_entity_aliases alias
		JOIN catalog_entities entity ON entity.id = alias.entity_id
		WHERE alias.library_id = ? AND alias.external_id = ? AND entity.kind = ?
		AND alias.namespace IN (`+placeholders(len(namespaces))+`)
		ORDER BY alias.namespace COLLATE "C" LIMIT 1`), args...).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("resolve provider ID owner: %w", err)
	}
	return owner, nil
}

// redirectsFromHeldIDs keeps the stated redirects on a chain from an ID the record holds: those
// whose fetched ID it holds, and, transitively, those whose fetched ID a kept redirect names.
func redirectsFromHeldIDs(stated []storedProviderRedirect, fromHeld func(storedProviderRedirect) bool) []storedProviderRedirect {
	kept, reached := []storedProviderRedirect{}, map[string]bool{}
	for _, redirect := range stated {
		if fromHeld(redirect) {
			kept = append(kept, redirect)
		}
	}
	for grew := true; grew; {
		grew = false
		for _, redirect := range kept {
			reached[PerformerIDProvider(redirect.namespace)+"\x00"+redirect.to] = true
		}
		for _, redirect := range stated {
			if reached[PerformerIDProvider(redirect.namespace)+"\x00"+redirect.from] && !slices.Contains(kept, redirect) {
				kept, grew = append(kept, redirect), true
			}
		}
	}
	return kept
}

// SupersededProviderIDs lists the entity's IDs in namespace that the provider says were merged
// into another ID the entity also holds: a refresh asks for the surviving ID instead.
func (database *Database) SupersededProviderIDs(ctx context.Context, entityID, namespace string) (map[string]bool, error) {
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin superseded provider IDs: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	entity, err := database.getCatalogEntityTx(ctx, tx, entityID)
	if err != nil {
		return nil, err
	}
	redirects, err := database.storedProviderRedirectsTx(ctx, tx, entity.LibraryID, entityID)
	if err != nil {
		return nil, err
	}
	// An ID is superseded when an ID later in its chain is the entity's too; a chain that loops or
	// runs past the hop limit supersedes nothing (it is parked for review).
	ends, _ := providerRedirectChainEnds(redirects)
	superseded := map[string]bool{}
	for _, end := range ends {
		if PerformerIDProvider(end.namespace) != PerformerIDProvider(namespace) {
			continue
		}
		for _, later := range end.chain[1:] {
			owner, err := database.providerIDOwnerTx(ctx, tx, entity.LibraryID, namespace, later)
			if err != nil {
				return nil, err
			}
			if owner == entityID {
				superseded[end.from] = true
				break
			}
		}
	}
	return superseded, tx.Commit()
}

// providerRedirectChainEnd is one held ID's redirect chain followed to its end.
type providerRedirectChainEnd struct {
	namespace, from, to string
	chain               []string
}

// providerRedirectChainEnds follows each stated redirect's chain to its end, transitively: Tinna
// redirected to Tina Mabel, redirected in turn, ends at the last. A namespace whose redirects loop,
// name two survivors for one ID, or run past providerRedirectHopLimit is parked whole, for review.
func providerRedirectChainEnds(redirects []storedProviderRedirect) ([]providerRedirectChainEnd, []PerformerIdentityParked) {
	next := map[string]map[string]string{}
	conflicted := map[string]bool{}
	for _, redirect := range redirects {
		if next[redirect.namespace] == nil {
			next[redirect.namespace] = map[string]string{}
		}
		if to, found := next[redirect.namespace][redirect.from]; found && to != redirect.to {
			conflicted[redirect.namespace] = true
		}
		next[redirect.namespace][redirect.from] = redirect.to
	}
	ends, parked := []providerRedirectChainEnd{}, []PerformerIdentityParked{}
	for _, namespace := range slices.Sorted(maps.Keys(next)) {
		edges := next[namespace]
		found, reason, chainOf := []providerRedirectChainEnd{}, "", []string(nil)
		if conflicted[namespace] {
			reason, chainOf = PerformerIdentityRedirectConflict, slices.Sorted(maps.Keys(edges))
		}
		for _, from := range slices.Sorted(maps.Keys(edges)) {
			if reason != "" {
				break
			}
			chain, seen := []string{from}, map[string]bool{from: true}
			for current := from; ; {
				to, more := edges[current]
				if !more {
					break
				}
				chain = append(chain, to)
				if seen[to] {
					reason, chainOf = PerformerIdentityRedirectCycle, chain
					break
				}
				if len(chain)-1 > providerRedirectHopLimit {
					reason, chainOf = PerformerIdentityRedirectTooLong, chain
					break
				}
				seen[to], current = true, to
			}
			found = append(found, providerRedirectChainEnd{namespace: namespace, from: from, to: chain[len(chain)-1], chain: chain})
		}
		if reason != "" {
			parked = append(parked, PerformerIdentityParked{Namespace: namespace, Reason: reason, Chain: chainOf})
			continue
		}
		ends = append(ends, found...)
	}
	return ends, parked
}

// followProviderRedirectsTx follows the provider redirects stated on a performer, each chain to its
// end: an unheld surviving ID is attached to it (the old IDs stay, superseded, so references to them
// still resolve), and a surviving ID another performer holds merges the two, the survivor by the
// rule, unless an operator separated them. A chain that loops or runs past the hop limit is parked
// for review. It stops after one merge, returning the survivor and true; otherwise it returns the
// entity and false.
func (database *Database) followProviderRedirectsTx(ctx context.Context, tx *sql.Tx, entity CatalogEntity, apply bool,
	outcome *PerformerIdentityOutcome, now time.Time) (string, bool, error) {
	current := entity.ID
	followed, parkedNamespaces := map[string]bool{}, map[string]bool{}
	// Each round reads the redirects the record states now: a merge brings the other record's
	// claims, which may continue a chain. A round that follows nothing new ends the walk.
	for round := 0; round <= providerRedirectHopLimit; round++ {
		stated, err := database.storedProviderRedirectsTx(ctx, tx, entity.LibraryID, current)
		if err != nil {
			return "", false, err
		}
		ends, parked := providerRedirectChainEnds(stated)
		// The longest chain from a held ID first, so a survivor is reported from where it starts.
		slices.SortStableFunc(ends, func(left, right providerRedirectChainEnd) int { return len(right.chain) - len(left.chain) })
		for _, chain := range parked {
			if !parkedNamespaces[chain.Namespace] {
				parkedNamespaces[chain.Namespace] = true
				chain.EntityID = current
				outcome.Parked = append(outcome.Parked, chain)
			}
		}
		progressed := false
		for _, redirect := range ends {
			// Several held IDs may lead to one survivor: it is followed once.
			if parkedNamespaces[redirect.namespace] || followed[redirect.namespace+"\x00"+redirect.to] {
				continue
			}
			followed[redirect.namespace+"\x00"+redirect.to], progressed = true, true
			merges := len(outcome.Merged)
			if err := database.followProviderRedirectTx(ctx, tx, entity, &current, redirect, apply, outcome, now); err != nil {
				return "", false, err
			}
			if len(outcome.Merged) > merges {
				// One merge per step, whichever record survives (a survivor that kept
				// its ID went on to the next merge in the same transaction): the caller commits it and
				// starts again from the survivor.
				return current, true, nil
			}
		}
		if !progressed {
			break
		}
	}
	return current, false, nil
}

// followProviderRedirectTx follows one held ID's chain to its surviving ID (see
// followProviderRedirectsTx), updating current after a merge.
func (database *Database) followProviderRedirectTx(ctx context.Context, tx *sql.Tx, entity CatalogEntity, currentID *string,
	redirect providerRedirectChainEnd, apply bool, outcome *PerformerIdentityOutcome, now time.Time) error {
	current := *currentID
	owner, err := database.providerIDOwnerTx(ctx, tx, entity.LibraryID, redirect.namespace, redirect.to)
	if err != nil {
		return err
	}
	switch {
	case owner == current:
	case owner == "":
		outcome.Repointed = append(outcome.Repointed, PerformerIdentityRedirect{EntityID: current,
			Namespace: redirect.namespace, From: redirect.from, To: redirect.to})
		if apply {
			if err := database.insertCatalogEntityAlias(ctx, tx, current, CreateCatalogEntityAliasParams{
				Namespace: redirect.namespace, ExternalID: redirect.to}, now); err != nil {
				return err
			}
			// The merged ID is retired into the one just attached now, from the provider's own
			// word, not at the next refresh (until then the record showed two
			// current IDs from one provider).
			if err := database.markRetiredProviderIDsTx(ctx, tx, current); err != nil {
				return err
			}
		}
	default:
		other, err := database.getCatalogEntityTx(ctx, tx, owner)
		if err != nil {
			return err
		}
		if other.Kind != entity.Kind || other.LibraryID != entity.LibraryID {
			return nil
		}
		separated, err := database.performerPairSeparatedTx(ctx, tx, current, owner)
		if err != nil {
			return err
		}
		if separated {
			outcome.Skipped = append(outcome.Skipped, PerformerIdentitySkip{EntityID: current, OtherID: owner, Reason: PerformerIdentityOperatorSeparated})
			return nil
		}
		// A name-only pair waiting for an administrator is not merged by a redirect either.
		if waiting, err := database.nameOnlyProposalWaitingTx(ctx, tx, current, owner, now); err != nil || waiting {
			if err != nil {
				return err
			}
			outcome.Skipped = append(outcome.Skipped, PerformerIdentitySkip{EntityID: current, OtherID: owner, Reason: PerformerIdentityAwaitingReview})
			return nil
		}
		first, err := database.performerProfileTx(ctx, tx, current)
		if err != nil {
			return err
		}
		second, err := database.performerProfileTx(ctx, tx, owner)
		if err != nil {
			return err
		}
		// A redirect joins its provider's two IDs; a pair also holding two StashDB people
		// (another provider redirected) stays apart.
		if err := database.checkPerformerProviderIDsTx(ctx, tx, entity.LibraryID, []string{current, owner}, nil, nil); err != nil {
			var conflict *PerformerProviderIDsError
			if !errors.As(err, &conflict) {
				return err
			}
			// The redirect joins one provider's IDs, but the pair still holds two StashDB people
			// StashDB has not joined: proposed for an administrator, never merged.
			evidence := performerIdentityEvidence{Rule: "provider_redirect/1", LocalEntityIDs: []string{current, owner},
				NameKeys: []string{}, Corroborations: []string{performerIdentityProviderRedirect},
				Contradictions: []string{performerIdentityStashDBPeopleDiffer}, Entities: []performerIdentityEntityRef{
					first.reference(), second.reference()}, StashDBPeople: conflict.IDs}
			outcome.Proposed = append(outcome.Proposed, PerformerIdentityPair{EntityID: current, OtherID: owner})
			if apply {
				return database.proposePerformerIdentityTx(ctx, tx, first, second, evidence, now)
			}
			return nil
		}
		// StashDB's redirect is its own word and decides the pair. Another provider's redirect is
		// weighed like any evidence: a contradicted pair is proposed, not merged (// two ThePornDB "Alpha Person" records from the US and Australia merged when one redirected
		// to the other).
		if !IsStashDBNamespace(redirect.namespace) || tmdbPeopleDiffer(first, second) {
			contradictions := performerContradictions(first, second)
			decided := map[string]bool{}
			ambiguous := false
			for _, profile := range []performerProfile{first, second} {
				namesakes, err := database.performerStashDBNamesakesTx(ctx, tx, profile)
				if err != nil {
					return err
				}
				if len(namesakes.people) > 0 {
					ambiguous = true
					if apply {
						if err := database.proposeStashDBNamesakesTx(ctx, tx, profile, namesakes.matches, decided, outcome, now); err != nil {
							return err
						}
					}
				}
			}
			if ambiguous {
				contradictions = append(contradictions, performerIdentityAmbiguousStashDB)
			}
			if len(contradictions) > 0 {
				outcome.Proposed = append(outcome.Proposed, PerformerIdentityPair{EntityID: current, OtherID: owner})
				if !apply {
					return nil
				}
				return database.proposePerformerIdentityTx(ctx, tx, first, second, performerIdentityEvidence{
					Rule: "provider_redirect/1", LocalEntityIDs: []string{current, owner}, NameKeys: []string{},
					Corroborations: []string{performerIdentityProviderRedirect}, Contradictions: contradictions,
					Entities: []performerIdentityEntityRef{first.reference(), second.reference()}}, now)
			}
		}
		survivor, source := performerIdentitySurvivor(first, second)
		outcome.Merged = append(outcome.Merged, PerformerIdentityMerge{SurvivorID: survivor.entity.ID, SourceID: source.entity.ID})
		if !apply {
			return nil
		}
		encoded, err := json.Marshal(map[string]any{"rule": "provider_redirect/1", "namespace": redirect.namespace,
			"from": redirect.from, "to": redirect.to, "chain": redirect.chain, "localEntityIds": []string{current, owner}})
		if err != nil {
			return err
		}
		// StashDB joined the two (a redirect): a pending proposal of the pair settles as an
		// upstream join, before the merge moves the source's other items.
		if err := database.settlePerformerIdentityPairTx(ctx, tx, current, owner, PerformerIdentityUpstreamReviewer, now); err != nil {
			return err
		}
		if err := database.mergeCatalogEntitiesWithEvidenceTx(ctx, tx, survivor.entity.ID, source.entity.ID,
			ProviderRedirectMergeReason, string(encoded)); err != nil {
			return err
		}
		if err := database.settleEntityMergeItemsTx(ctx, tx, current, owner, now); err != nil {
			return err
		}
		*currentID = survivor.entity.ID
	}
	return nil
}

// Only pending items move: a decided item names the records it was decided about, and the
// separation check reads those through their merges (performerPairSeparatedTx).
//
// remapPerformerIdentityItemsTx moves the performer identity items naming a performer merged away
// to its survivor, on every merge: manual, automatic, a redirect's, an unsplit's (// items were stored on the lower ID of a pair and settled only for the pair merged, so a pair whose
// records reached one survivor through other merges stayed pending on a deleted record, and Match
// Review offered to merge it). An item whose two records are now one is settled as matched; one
// that now names the same pair as another item gives way to the one with the firmer decision (an
// operator's "not the same" over a pending proposal over a settled one).
//
// A pending item carrying name-only split IDs holds its pair for an administrator
// (nameOnlyProposalWaitingTx), so a collision of two pending items loses neither the hold nor the
// richer proposal (the suggestion was deleted and the next check merged the pair
// automatically; then the suggestion won and deleted a provider ID move, Move ID and its stored
// correction with it): a pure name-only suggestion gives way to any other pending proposal, which
// takes its split IDs, and two name-only suggestions become one carrying both splits' IDs. An
// operator's "not the same" still wins over both. It returns the items carrying split IDs that
// named the source, as they were, for the merge snapshot: an unmerge writes the hold back for the
// restored record (restoreNameOnlySuggestionsTx).
func (database *Database) remapPerformerIdentityItemsTx(ctx context.Context, tx *sql.Tx, survivorID, sourceID string,
	now time.Time) ([]catalogMergeNameOnlySuggestion, error) {
	prefix := MetadataMatchKindPerformerIdentity + ":"
	var survivorName string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT name FROM catalog_entities WHERE id = ?`), survivorID).Scan(&survivorName); err != nil &&
		!errors.Is(err, sql.ErrNoRows) {
		return nil, fmt.Errorf("read a merge survivor: %w", err)
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, provider_id, entity_id, external_id, review_status, evidence_json
		FROM metadata_provider_match_candidates WHERE match_kind = ? AND review_status = ? AND (entity_id = ? OR external_id = ?)
		ORDER BY id`+database.metadataMatchWriteLock()), MetadataMatchKindPerformerIdentity, MetadataMatchPending, sourceID, prefix+sourceID)
	if err != nil {
		return nil, fmt.Errorf("read performer identity items to remap: %w", err)
	}
	type item struct{ id, provider, first, second, status, evidence string }
	items, splits := []item{}, []item{}
	for rows.Next() {
		var row item
		var external string
		if err := rows.Scan(&row.id, &row.provider, &row.first, &external, &row.status, &row.evidence); err != nil {
			_ = rows.Close()
			return nil, err
		}
		// A record's ambiguous-split item names the record alone.
		if !strings.HasPrefix(external, prefix) {
			splits = append(splits, row)
			continue
		}
		row.second = strings.TrimPrefix(external, prefix)
		items = append(items, row)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var suggestions []catalogMergeNameOnlySuggestion
	for _, row := range items {
		if events, _ := nameOnlySplitEvents(row.evidence); len(events) > 0 {
			other := row.second
			if other == sourceID {
				other = row.first
			}
			suggestions = append(suggestions, catalogMergeNameOnlySuggestion{ProviderID: row.provider, OtherID: other,
				SplitEventIDs: events, Evidence: row.evidence})
		}
	}
	rank := map[string]int{MetadataMatchKeepSeparate: 3, MetadataMatchPending: 2}
	for _, row := range splits {
		// The survivor holds the record's IDs now: the question moves to it, once.
		var existing int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_provider_match_candidates
			WHERE provider_id = ? AND entity_id = ? AND external_id = ?`), row.provider, survivorID,
			"performer_split:"+survivorID).Scan(&existing); err != nil {
			return nil, fmt.Errorf("find a remapped performer split item: %w", err)
		}
		statement, args := `DELETE FROM metadata_provider_match_candidates WHERE id = ?`, []any{row.id}
		if existing == 0 {
			statement = `UPDATE metadata_provider_match_candidates SET entity_id = ?, external_id = ?, evidence_json = ?,
				updated_at = ? WHERE id = ?`
			args = []any{survivorID, "performer_split:" + survivorID, remapPerformerIdentityEvidence(row.evidence, sourceID, survivorID, survivorName),
				formatTime(now), row.id}
		}
		if _, err := tx.ExecContext(ctx, database.bind(statement), args...); err != nil {
			return nil, fmt.Errorf("remap a performer split item: %w", err)
		}
	}
	for _, row := range items {
		first, second := row.first, row.second
		if first == sourceID {
			first = survivorID
		}
		if second == sourceID {
			second = survivorID
		}
		if first == second {
			// The two records are one now: whatever was proposed or decided about them is settled.
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
				reviewed_by = CASE WHEN review_status = ? THEN 'system' ELSE reviewed_by END, reviewed_at = ?, updated_at = ?
				WHERE id = ? AND review_status <> ?`), MetadataMatchMatched, MetadataMatchPending, formatTime(now), formatTime(now),
				row.id, MetadataMatchMatched); err != nil {
				return nil, fmt.Errorf("settle a merged performer identity item: %w", err)
			}
			continue
		}
		if second < first {
			first, second = second, first
		}
		var otherID, otherStatus, otherEvidence string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id, review_status, evidence_json FROM metadata_provider_match_candidates
			WHERE provider_id = ? AND entity_id = ? AND external_id = ? AND id <> ?`+database.metadataMatchWriteLock()),
			row.provider, first, prefix+second, row.id).Scan(&otherID, &otherStatus, &otherEvidence)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("find a remapped performer identity item: %w", err)
		}
		evidence := remapPerformerIdentityEvidence(row.evidence, sourceID, survivorID, survivorName)
		if otherID != "" {
			// Two pending items: the richer one stays (a pure name-only suggestion gives way to a
			// provider ID move or a corroborated proposal, whose decision it would lose), and it
			// takes the other's split event IDs, so the hold on the pair survives the collision.
			rowEvents, rowPure := nameOnlySplitEvents(row.evidence)
			otherEvents, otherPure := nameOnlySplitEvents(otherEvidence)
			bothPending := otherStatus == MetadataMatchPending
			drop := row.id
			if rank[row.status] > rank[otherStatus] || (bothPending && !rowPure && otherPure) {
				drop = otherID
			}
			if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_match_candidates WHERE id = ?`), drop); err != nil {
				return nil, fmt.Errorf("remove a duplicate performer identity item: %w", err)
			}
			if drop == row.id {
				if bothPending && len(rowEvents) > 0 {
					if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET evidence_json = ?,
						updated_at = ? WHERE id = ?`), unionNameOnlySplitEvents(otherEvidence, rowEvents),
						formatTime(now), otherID); err != nil {
						return nil, fmt.Errorf("join name-only performer suggestions: %w", err)
					}
				}
				continue
			}
			if bothPending {
				evidence = unionNameOnlySplitEvents(evidence, otherEvents)
			}
		}
		var name string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT name FROM catalog_entities WHERE id = ?`), second).Scan(&name); err != nil &&
			!errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("read a remapped performer: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET entity_id = ?, external_id = ?,
			display_name = ?, evidence_json = ?, updated_at = ? WHERE id = ?`), first, prefix+second, name,
			evidence, formatTime(now), row.id); err != nil {
			return nil, fmt.Errorf("remap a performer identity item: %w", err)
		}
	}
	return suggestions, nil
}

// remapPerformerIdentityEvidence names the survivor wherever an item's evidence named the record
// merged away: the pair, the entity references and, on a provider ID move, each stored move's
// source or destination and the records its credits and scene suppressions name (// a move whose source was merged away still named it, and Move ID failed on a deleted record).
// The move's stored fingerprint (rehomeInputs) stays as it was, a record of what was proposed: Move
// ID resolves the move from the library as it is when clicked (decidePerformerRehomeTx), and the
// check the merge queues refreshes what Match Review shows (queuePerformerRehomeHoldersTx). A move
// whose destination was merged away records it (retargetedFrom): the card shown named that record,
// not the survivor, so Move ID refuses it until the check proposes the move again.
func remapPerformerIdentityEvidence(evidence, sourceID, survivorID, survivorName string) string {
	var decoded map[string]any
	if json.Unmarshal([]byte(evidence), &decoded) != nil {
		return evidence
	}
	if ids, ok := decoded["localEntityIds"].([]any); ok {
		for index, id := range ids {
			if id == sourceID {
				ids[index] = survivorID
			}
		}
	}
	rename := func(fields map[string]any, idKey, nameKey string) {
		if fields[idKey] != sourceID {
			return
		}
		fields[idKey] = survivorID
		if _, ok := fields[nameKey]; ok && nameKey != "" && survivorName != "" {
			fields[nameKey] = survivorName
		}
	}
	each := func(value any, visit func(map[string]any)) {
		if list, ok := value.([]any); ok {
			for _, entry := range list {
				if fields, ok := entry.(map[string]any); ok {
					visit(fields)
				}
			}
		}
	}
	each(decoded["entities"], func(entity map[string]any) { rename(entity, "id", "name") })
	retargeted := false
	each(decoded["rehomes"], func(move map[string]any) {
		retargeted = retargeted || move["destinationId"] == sourceID
		rename(move, "sourceId", "sourceName")
		rename(move, "destinationId", "destinationName")
		each(move["credits"], func(credit map[string]any) { rename(credit, "entityId", "") })
		each(move["sceneSuppressions"], func(suppression map[string]any) {
			rename(suppression, "entityId", "")
			rename(suppression, "retainedEntityId", "")
		})
	})
	if retargeted {
		from, _ := decoded["retargetedFrom"].([]any)
		if !slices.Contains(from, any(sourceID)) {
			decoded["retargetedFrom"] = append(from, sourceID)
		}
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return evidence
	}
	return string(encoded)
}

// performerIdentityRule is the rule an item's evidence names.
func performerIdentityRule(evidence string) string {
	var decoded struct {
		Rule string `json:"rule"`
	}
	_ = json.Unmarshal([]byte(evidence), &decoded)
	return decoded.Rule
}

// nameOnlySplitEvents reads the split event IDs an item carries, whatever its rule, and whether it
// is a pure name-only suggestion (rule name_only_detach). An item with IDs holds its pair for an
// administrator (nameOnlyProposalWaitingTx): a name-only suggestion a merge collapsed onto a
// richer proposal of the same pair, a provider ID move or a corroborated proposal, leaves its IDs
// on that proposal.
func nameOnlySplitEvents(evidence string) (events []string, pure bool) {
	var decoded struct {
		Rule          string   `json:"rule"`
		SplitEventIDs []string `json:"splitEventIds"`
	}
	if json.Unmarshal([]byte(evidence), &decoded) != nil {
		return nil, false
	}
	return decoded.SplitEventIDs, decoded.Rule == performerNameOnlyDetach
}

// nameOnlyHoldEvidence is a pure name-only suggestion built from an item's evidence: the pair, its
// names and studio networks, and the split event IDs given, with no rule-specific evidence. An
// unmerge restores the hold with it, and leaves the richer proposal where the merge moved it.
func nameOnlyHoldEvidence(evidence string, events []string) string {
	if _, pure := nameOnlySplitEvents(evidence); pure {
		return withNameOnlySplitEvents(evidence, events)
	}
	var decoded performerIdentityEvidence
	if json.Unmarshal([]byte(evidence), &decoded) != nil {
		return withNameOnlySplitEvents(evidence, events)
	}
	hold := performerIdentityEvidence{Rule: performerNameOnlyDetach, LocalEntityIDs: decoded.LocalEntityIDs,
		NameKeys: nonNilStrings(decoded.NameKeys), Corroborations: []string{}, Contradictions: []string{},
		Entities: decoded.Entities, StudioNetworks: decoded.StudioNetworks}
	encoded, err := json.Marshal(hold)
	if err != nil {
		return withNameOnlySplitEvents(evidence, events)
	}
	return withNameOnlySplitEvents(string(encoded), events)
}

// unionNameOnlySplitEvents is evidence with the split event IDs it carries and those given.
func unionNameOnlySplitEvents(evidence string, events []string) string {
	if len(events) == 0 {
		return evidence
	}
	stored, _ := nameOnlySplitEvents(evidence)
	return withNameOnlySplitEvents(evidence, append(slices.Clone(stored), events...))
}

// withNameOnlySplitEvents sets an item's split event IDs, sorted and once each, and leaves the
// rest of its evidence as it is; with none it drops the key, and the item stops holding its pair.
func withNameOnlySplitEvents(evidence string, events []string) string {
	var decoded map[string]any
	if json.Unmarshal([]byte(evidence), &decoded) != nil {
		return evidence
	}
	events = slices.Compact(slices.Sorted(slices.Values(events)))
	if len(events) == 0 {
		delete(decoded, "splitEventIds")
	} else {
		decoded["splitEventIds"] = events
	}
	encoded, err := json.Marshal(decoded)
	if err != nil {
		return evidence
	}
	return string(encoded)
}

// dropNameOnlySplitEventsTx takes the split event IDs off the library's pending items that carry
// them, whatever their rule. A pure name-only suggestion left with none goes: no split that
// proposed it is still applied. A richer proposal left with none stays, as the proposal it is, and
// no longer holds its pair.
func (database *Database) dropNameOnlySplitEventsTx(ctx context.Context, tx *sql.Tx, libraryID string, events []string,
	now time.Time) error {
	if len(events) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, evidence_json FROM metadata_provider_match_candidates
		WHERE library_id = ? AND match_kind = ? AND review_status = ?
		AND jsonb_exists_any(velvet_try_jsonb(evidence_json) -> 'splitEventIds', CAST(? AS text[]))
		ORDER BY id`+database.metadataMatchWriteLock()), libraryID, MetadataMatchKindPerformerIdentity, MetadataMatchPending,
		events)
	if err != nil {
		return fmt.Errorf("find name-only performer suggestions of a split: %w", err)
	}
	type item struct{ id, evidence string }
	var items []item
	for rows.Next() {
		var row item
		if err := rows.Scan(&row.id, &row.evidence); err != nil {
			_ = rows.Close()
			return err
		}
		items = append(items, row)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range items {
		kept, pure := nameOnlySplitEvents(row.evidence)
		kept = slices.DeleteFunc(kept, func(event string) bool { return slices.Contains(events, event) })
		statement, args := `DELETE FROM metadata_provider_match_candidates WHERE id = ?`, []any{row.id}
		if len(kept) > 0 || !pure {
			statement = `UPDATE metadata_provider_match_candidates SET evidence_json = ?, updated_at = ? WHERE id = ?`
			args = []any{withNameOnlySplitEvents(row.evidence, kept), formatTime(now), row.id}
		}
		if _, err := tx.ExecContext(ctx, database.bind(statement), args...); err != nil {
			return fmt.Errorf("remove a split from its name-only performer suggestion: %w", err)
		}
	}
	return nil
}

// restoreNameOnlySuggestionsTx writes back, for a performer an unmerge restored, the pending
// name-only suggestions its merge recorded (the unmerge restored the detached
// record with no suggestion, and the next check merged it into its namesake automatically).
//
// An unmerge leaves the other identity items where the merge moved them: they are decisions about
// the survivor, read back through merges. A name-only suggestion is a hold on the detached record
// itself, and nothing else stores the namesake it was proposed against (the split event names only
// the records it split), so the merge snapshot keeps the suggestions, as it keeps the source's
// aliases and scenes, and the unmerge restores them. Only splits that are still applied count:
// their IDs come off the items the merge carried them to, a survivor's item left with none goes,
// and each pair the record is not separated from (the unmerge itself separates it from the
// survivor) gets its suggestion back, waiting for an administrator.
func (database *Database) restoreNameOnlySuggestionsTx(ctx context.Context, tx *sql.Tx, libraryID, restoredID string,
	suggestions []catalogMergeNameOnlySuggestion, now time.Time) error {
	var recorded []string
	for _, suggestion := range suggestions {
		recorded = append(recorded, suggestion.SplitEventIDs...)
	}
	if len(recorded) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id FROM catalog_entity_split_events
		WHERE library_id = ? AND id = ANY(CAST(? AS text[])) AND reversed_at = '' AND reason = ?`),
		libraryID, slices.Compact(slices.Sorted(slices.Values(recorded))), performerNameOnlySplitReason)
	if err != nil {
		return fmt.Errorf("read applied name-only splits: %w", err)
	}
	applied := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		applied[id] = true
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if len(applied) == 0 {
		return nil
	}
	if err := database.dropNameOnlySplitEventsTx(ctx, tx, libraryID, slices.Sorted(maps.Keys(applied)), now); err != nil {
		return err
	}
	type restore struct {
		provider, evidence string
		events             []string
	}
	restores, order := map[[2]string]*restore{}, [][2]string{}
	for _, suggestion := range suggestions {
		events := slices.DeleteFunc(slices.Clone(suggestion.SplitEventIDs), func(event string) bool { return !applied[event] })
		if len(events) == 0 {
			continue
		}
		other, err := database.resolveMergedCatalogEntityTx(ctx, tx, libraryID, suggestion.OtherID)
		if errors.Is(err, ErrCatalogEntityNotFound) || (err == nil && other == restoredID) {
			continue
		}
		if err != nil {
			return err
		}
		pair := [2]string{restoredID, other}
		if pair[1] < pair[0] {
			pair[0], pair[1] = pair[1], pair[0]
		}
		if existing := restores[pair]; existing != nil {
			existing.events = append(existing.events, events...)
			continue
		}
		// The hold comes back, not the richer proposal it may have ridden on: that stays where the
		// merge moved it, as every other identity item does.
		evidence := nameOnlyHoldEvidence(suggestion.Evidence, nil)
		if other != suggestion.OtherID {
			var otherName string
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT name FROM catalog_entities WHERE id = ?`), other).Scan(&otherName); err != nil {
				return fmt.Errorf("read a restored suggestion's performer: %w", err)
			}
			evidence = remapPerformerIdentityEvidence(evidence, suggestion.OtherID, other, otherName)
		}
		restores[pair] = &restore{provider: suggestion.ProviderID, evidence: evidence, events: events}
		order = append(order, pair)
	}
	separated, err := database.performerPairsSeparatedTx(ctx, tx, order, true, "")
	if err != nil {
		return err
	}
	prefix := MetadataMatchKindPerformerIdentity + ":"
	for _, pair := range order {
		if separated[pair] {
			continue
		}
		next := restores[pair]
		var name string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT name FROM catalog_entities WHERE id = ?`), pair[1]).Scan(&name); err != nil {
			return fmt.Errorf("read a restored suggestion's performer: %w", err)
		}
		var id, status, stored string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id, review_status, evidence_json FROM metadata_provider_match_candidates
			WHERE provider_id = ? AND entity_id = ? AND external_id = ?`+database.metadataMatchWriteLock()),
			next.provider, pair[0], prefix+pair[1]).Scan(&id, &status, &stored)
		switch {
		case errors.Is(err, sql.ErrNoRows):
			if id, err = newUUIDv7(); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_match_candidates
				(id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,review_status,
				available,reviewed_by,observed_at,reviewed_at,updated_at,match_kind) VALUES (?,?,?,?,?,?,?,?,?,TRUE,'',?,NULL,?,?)`),
				id, next.provider, libraryID, pair[0], string(CatalogEntityPerformer), prefix+pair[1], name,
				withNameOnlySplitEvents(next.evidence, next.events), MetadataMatchPending, formatTime(now), formatTime(now),
				MetadataMatchKindPerformerIdentity); err != nil {
				return fmt.Errorf("restore a name-only performer suggestion: %w", err)
			}
		case err != nil:
			return fmt.Errorf("find a restored name-only performer suggestion: %w", err)
		case status == MetadataMatchKeepSeparate:
			// An administrator's "not the same" stands.
		case status == MetadataMatchPending:
			// A pending item of the pair takes the restored IDs and keeps its own evidence: a
			// provider ID move or a corroborated proposal stays what it is, and holds the pair.
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET evidence_json = ?,
				updated_at = ? WHERE id = ?`), unionNameOnlySplitEvents(stored, next.events), formatTime(now), id); err != nil {
				return fmt.Errorf("restore a name-only performer suggestion: %w", err)
			}
		default:
			// A settled item of the pair waits for an administrator again, as the suggestion did.
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET display_name = ?,
				evidence_json = ?, review_status = ?, reviewed_by = '', reviewed_at = NULL, observed_at = ?, updated_at = ?
				WHERE id = ?`), name, withNameOnlySplitEvents(next.evidence, next.events), MetadataMatchPending, formatTime(now),
				formatTime(now), id); err != nil {
				return fmt.Errorf("restore a name-only performer suggestion: %w", err)
			}
		}
	}
	return nil
}

// nameOnlyProposalWaitingTx reports whether the pair has a pending name-only performer_identity
// item an earlier check proposed (observed before now): the possible-same-performer list holds it
// for an administrator, and no check merges, dismisses or rewrites it.
// One this check proposed a moment ago may still be decided again within it.
//
// A pending item carrying a name-only split's ID holds the pair whatever its rule, corroborations
// or provider ID moves, and from the moment it is written (a merge collapsed a
// name-only suggestion onto a pair's provider ID move, and the hold was a row type the move did not
// have). Only an administrator's decision on the item, or undoing the split, lets the pair go.
func (database *Database) nameOnlyProposalWaitingTx(ctx context.Context, tx *sql.Tx, first, second string, now time.Time) (bool, error) {
	if second < first {
		first, second = second, first
	}
	var waiting int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_provider_match_candidates
		WHERE match_kind = ? AND review_status = ? AND entity_id = ? AND external_id = ? AND (`+nameOnlySplitHoldSQL+` OR
		(observed_at < ? AND evidence_json NOT LIKE ? AND evidence_json LIKE ? AND evidence_json LIKE ?))`),
		MetadataMatchKindPerformerIdentity, MetadataMatchPending, first, MetadataMatchKindPerformerIdentity+":"+second, formatTime(now),
		`%"stashdbPeople"%`, `%"contradictions":[]%`, `%"corroborations":[]%`).Scan(&waiting); err != nil {
		return false, fmt.Errorf("read a waiting performer proposal: %w", err)
	}
	return waiting > 0, nil
}

// nameOnlySplitHoldSQL matches an item whose evidence carries at least one split event ID.
const nameOnlySplitHoldSQL = `(CASE WHEN jsonb_typeof(velvet_try_jsonb(evidence_json) -> 'splitEventIds') = 'array'
	THEN jsonb_array_length(velvet_try_jsonb(evidence_json) -> 'splitEventIds') > 0 ELSE FALSE END)`

// nameOnlySplitHoldTx reports whether the pair has a pending item carrying a name-only split's ID.
func (database *Database) nameOnlySplitHoldTx(ctx context.Context, tx *sql.Tx, first, second string) (bool, error) {
	if second < first {
		first, second = second, first
	}
	var held bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM metadata_provider_match_candidates
		WHERE match_kind = ? AND review_status = ? AND entity_id = ? AND external_id = ? AND `+nameOnlySplitHoldSQL+`)`),
		MetadataMatchKindPerformerIdentity, MetadataMatchPending, first, MetadataMatchKindPerformerIdentity+":"+second).Scan(&held); err != nil {
		return false, fmt.Errorf("read a held performer pair: %w", err)
	}
	return held, nil
}

// settlePerformerIdentityPairTx marks the pair's pending performer_identity item matched: a later
// comparison of a merge's survivor merged the pair it had proposed.
// PerformerIdentityUpstreamReviewer is the reviewer of a proposal StashDB settled by joining the pair.
const PerformerIdentityUpstreamReviewer = "upstream"

func (database *Database) settlePerformerIdentityPairTx(ctx context.Context, tx *sql.Tx, first, second, reviewer string,
	now time.Time) error {
	if second < first {
		first, second = second, first
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
		reviewed_by = ?, reviewed_at = ?, updated_at = ? WHERE match_kind = ? AND review_status = ?
		AND entity_id = ? AND external_id = ?`), MetadataMatchMatched, reviewer, formatTime(now), formatTime(now),
		MetadataMatchKindPerformerIdentity, MetadataMatchPending, first, MetadataMatchKindPerformerIdentity+":"+second); err != nil {
		return fmt.Errorf("settle performer identity item: %w", err)
	}
	return nil
}

// settleEntityMergeItemsTx marks pending entity_merge items naming both entities matched: the
// merge they proposed happened.
func (database *Database) settleEntityMergeItemsTx(ctx context.Context, tx *sql.Tx, first, second string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, evidence_json FROM metadata_provider_match_candidates
		WHERE match_kind = ? AND review_status = ? AND entity_id IN (?, ?)`), MetadataMatchKindEntityMerge,
		MetadataMatchPending, first, second)
	if err != nil {
		return fmt.Errorf("read entity merge items: %w", err)
	}
	settle := []string{}
	for rows.Next() {
		var id, encoded string
		if err := rows.Scan(&id, &encoded); err != nil {
			_ = rows.Close()
			return err
		}
		var evidence struct {
			LocalEntityIDs []string `json:"localEntityIds"`
		}
		if json.Unmarshal([]byte(encoded), &evidence) == nil && slices.Contains(evidence.LocalEntityIDs, first) &&
			slices.Contains(evidence.LocalEntityIDs, second) {
			settle = append(settle, id)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, id := range settle {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
			reviewed_by = 'system', reviewed_at = ?, updated_at = ? WHERE id = ?`), MetadataMatchMatched,
			formatTime(now), formatTime(now), id); err != nil {
			return fmt.Errorf("settle entity merge item: %w", err)
		}
	}
	return nil
}

// MaxPerformerIdentityBatch bounds the performers one drain pass checks.
const MaxPerformerIdentityBatch = 100

// queuePerformerIdentityChecksTx queues performers for the identity check after tx commits.
func (database *Database) queuePerformerIdentityChecksTx(ctx context.Context, tx *sql.Tx, now time.Time, entityIDs ...string) error {
	// The repair preview rolls back its rows, but a PostgreSQL sequence cannot be rolled back.
	if ctx.Value(performerRepairSimulationKey{}) != nil {
		return nil
	}
	for _, id := range entityIDs {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO performer_identity_checks (entity_id, queued_at)
			VALUES (?, ?)`), id, formatTime(now)); err != nil {
			return fmt.Errorf("queue performer identity check: %w", err)
		}
	}
	return nil
}

// queuePerformerRehomeHoldersTx queues an identity check of the record holding each moving ID of
// the pending provider ID moves whose pair names one of the performers given, and of each move's
// source. A check proposes a move again only for the IDs its own record holds (performerRehomesTx),
// so after a merge or unmerge that changed either record of a move, only the holder's check shows
// Match Review the move as it is now, and takes the ID's move off a card toward a record the
// evidence no longer names (prunePerformerCheckRehomesTx). Move ID does not wait for it: it
// resolves the move when clicked (merging the move's destination away queued only
// the survivor, which does not hold the ID; a third record merged into either side, or an unmerge
// giving the ID back to the restored record, queued nothing).
func (database *Database) queuePerformerRehomeHoldersTx(ctx context.Context, tx *sql.Tx, libraryID string,
	entityIDs []string, now time.Time) error {
	prefix := MetadataMatchKindPerformerIdentity + ":"
	externals := make([]string, len(entityIDs))
	for index, id := range entityIDs {
		externals[index] = prefix + id
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT evidence_json FROM metadata_provider_match_candidates
		WHERE library_id = ? AND match_kind = ? AND review_status = ?
		AND (entity_id = ANY(CAST(? AS text[])) OR external_id = ANY(CAST(? AS text[])))
		AND velvet_try_jsonb(evidence_json) ->> 'rule' = ? ORDER BY id`), libraryID, MetadataMatchKindPerformerIdentity,
		MetadataMatchPending, entityIDs, externals, performerRehomeRule)
	if err != nil {
		return fmt.Errorf("find provider ID moves to check again: %w", err)
	}
	var moves []performerIdentityEvidence
	for rows.Next() {
		var encoded string
		if err := rows.Scan(&encoded); err != nil {
			_ = rows.Close()
			return err
		}
		var evidence performerIdentityEvidence
		if json.Unmarshal([]byte(encoded), &evidence) == nil {
			moves = append(moves, evidence)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return database.queueRehomeHolderChecksTx(ctx, tx, libraryID, moves, now)
}

// queueRehomeHolderChecksTx queues an identity check of each move's source and of the record
// holding each of its moving IDs now, once each, for the performers that still exist. The check
// proposes the move again, or settles it; it queues no check of its own, so nothing loops, and a
// pair a name-only split holds is proposed, not moved (planPerformerRehomeTx). Move ID queues it
// when it closes a card with nothing valid left (closeOutOfDatePerformerRehomeTx).
func (database *Database) queueRehomeHolderChecksTx(ctx context.Context, tx *sql.Tx, libraryID string,
	moves []performerIdentityEvidence, now time.Time) error {
	wanted := map[string]bool{}
	for _, evidence := range moves {
		for _, move := range evidence.Rehomes {
			wanted[move.SourceID] = true
			for _, alias := range move.Aliases {
				var holder string
				err := tx.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
					WHERE library_id = ? AND namespace = ? AND external_id = ?`), libraryID, alias.Namespace,
					alias.ExternalID).Scan(&holder)
				if err != nil && !errors.Is(err, sql.ErrNoRows) {
					return fmt.Errorf("find the holder of a moving provider ID: %w", err)
				}
				if holder != "" {
					wanted[holder] = true
				}
			}
		}
	}
	delete(wanted, "")
	if len(wanted) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id FROM catalog_entities
		WHERE library_id = ? AND kind = ? AND id = ANY(CAST(? AS text[])) ORDER BY id`), libraryID,
		string(CatalogEntityPerformer), slices.Sorted(maps.Keys(wanted)))
	if err != nil {
		return fmt.Errorf("find performers to check again: %w", err)
	}
	var queue []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return err
		}
		queue = append(queue, id)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return database.queuePerformerIdentityChecksTx(ctx, tx, now, queue...)
}

// prunePerformerRehomesTx takes the moves of the provider IDs given off every pending provider ID
// move whose move of them keep does not keep, one move at a time: a card's moves of other IDs stay
// on it with its split event IDs. A card left with no move becomes the name-only suggestion its
// split event IDs hold the pair with, or goes when it has none. Callers name what to keep:
//   - an identity check that has just proposed every move of its own IDs keeps exactly the pairs
//     it proposed, so a card toward a record the scene evidence no longer names (for one, after
//     unmerging the destination it was rewritten onto) goes even when its source still holds the
//     ID, and two live destinations of one ID both stay;
//   - a move that has just put the IDs on a record keeps its own pair and the cards from that
//     record, the holder now; every other card names a record that no longer holds them;
//   - a partial check keeps every card from the record holding the IDs.
//
// This only tidies Match Review: Move ID resolves every ID when clicked
// (decidePerformerRehomeTx), so a card this misses is answered, not refused for ever.
func (database *Database) prunePerformerRehomesTx(ctx context.Context, tx *sql.Tx, libraryID string,
	ids []catalogMergeAlias, keep func(move PerformerIdentityCorrection) bool, now time.Time) error {
	if len(ids) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, evidence_json FROM metadata_provider_match_candidates
		WHERE library_id = ? AND match_kind = ? AND review_status = ? AND velvet_try_jsonb(evidence_json) ->> 'rule' = ?
		ORDER BY id`+database.metadataMatchWriteLock()), libraryID, MetadataMatchKindPerformerIdentity, MetadataMatchPending,
		performerRehomeRule)
	if err != nil {
		return fmt.Errorf("find provider ID moves to prune: %w", err)
	}
	type item struct {
		id, encoded string
		evidence    performerIdentityEvidence
	}
	var pruned []item
	for rows.Next() {
		var row item
		if err := rows.Scan(&row.id, &row.encoded); err != nil {
			_ = rows.Close()
			return err
		}
		if json.Unmarshal([]byte(row.encoded), &row.evidence) != nil {
			continue
		}
		kept := slices.DeleteFunc(slices.Clone(row.evidence.Rehomes), func(move PerformerIdentityCorrection) bool {
			return !keep(move) && slices.ContainsFunc(move.Aliases, func(alias catalogMergeAlias) bool {
				return slices.Contains(ids, alias)
			})
		})
		if len(kept) != len(row.evidence.Rehomes) {
			row.evidence.Rehomes = kept
			pruned = append(pruned, row)
		}
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, row := range pruned {
		statement, args := `DELETE FROM metadata_provider_match_candidates WHERE id = ?`, []any{row.id}
		events, _ := nameOnlySplitEvents(row.encoded)
		switch {
		case len(row.evidence.Rehomes) > 0:
			evidence := row.evidence
			if !slices.ContainsFunc(evidence.Rehomes, func(move PerformerIdentityCorrection) bool {
				return move.Proposal == performerIdentityAmbiguousStashDB
			}) {
				evidence.Contradictions = slices.DeleteFunc(evidence.Contradictions, func(code string) bool {
					return code == performerIdentityAmbiguousStashDB
				})
			}
			inputs, _, err := database.performerRehomeInputsTx(ctx, tx, libraryID, evidence)
			if err != nil && !errors.Is(err, ErrMetadataClaimInvalid) {
				return err
			}
			evidence.RehomeInputs = inputs
			encoded, err := json.Marshal(evidence)
			if err != nil {
				return err
			}
			statement = `UPDATE metadata_provider_match_candidates SET evidence_json = ?, updated_at = ? WHERE id = ?`
			args = []any{string(encoded), formatTime(now), row.id}
		case len(events) > 0:
			statement = `UPDATE metadata_provider_match_candidates SET evidence_json = ?, updated_at = ? WHERE id = ?`
			args = []any{nameOnlyHoldEvidence(row.encoded, events), formatTime(now), row.id}
		}
		if _, err := tx.ExecContext(ctx, database.bind(statement), args...); err != nil {
			return fmt.Errorf("prune a provider ID move: %w", err)
		}
	}
	return nil
}

// rehomeMovesPair reports whether the move runs between the two records, either way.
func rehomeMovesPair(move PerformerIdentityCorrection, first, second string) bool {
	return move.SourceID == first && move.DestinationID == second || move.SourceID == second && move.DestinationID == first
}

// queueScenePerformerIdentityChecksTx queues every performer on a scene.
func (database *Database) queueScenePerformerIdentityChecksTx(ctx context.Context, tx *sql.Tx, sceneID string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO performer_identity_checks (entity_id, queued_at)
		SELECT rel.entity_id, ? FROM scene_entity_relationships rel
		JOIN catalog_entities entity ON entity.id = rel.entity_id AND entity.kind = ?
		WHERE rel.scene_id = ?`), formatTime(now), CatalogEntityPerformer, sceneID); err != nil {
		return fmt.Errorf("queue scene performer identity checks: %w", err)
	}
	return nil
}

const (
	performerIdentityBatchBudget       = 2 * time.Second
	performerIdentityCheckTimeout      = 30 * time.Second
	performerIdentityQueueWriteTimeout = 5 * time.Second
	performerIdentityMaxAttempts       = 5
)

// ReconcileQueuedPerformerIdentities drains ready performers in queue order from quiet libraries.
// The batch budget decides when to stop starting checks. An ongoing check can
// use its own deadline, subject to shutdown. Failed checks move to the back,
// and a performer waiting out a retry delay is not started by a newer request.
func (database *Database) ReconcileQueuedPerformerIdentities(ctx context.Context, limit int) (int, error) {
	if limit < 1 || limit > MaxPerformerIdentityBatch {
		limit = MaxPerformerIdentityBatch
	}
	batchContext, cancelBatch := context.WithTimeout(ctx, performerIdentityBatchBudget)
	defer cancelBatch()
	now := time.Now().UTC()
	deferred := database.metadataApplyActivity.deferredLibraries(now)
	rows, err := database.sql.QueryContext(batchContext, database.bind(`WITH head AS (
		SELECT entity_id, library_id, MIN(seq) AS first_seq FROM (
			SELECT queued.entity_id, entity.library_id, queued.seq FROM performer_identity_checks queued
			JOIN catalog_entities entity ON entity.id = queued.entity_id
			WHERE EXISTS (SELECT 1 FROM libraries WHERE id <> ALL(?::varchar[]))
				AND entity.library_id <> ALL(?::varchar[])
				AND queued.retry_at <= ?
				AND NOT EXISTS (SELECT 1 FROM performer_identity_checks waiting
					WHERE waiting.entity_id = queued.entity_id AND waiting.retry_at > ?)
			ORDER BY queued.seq LIMIT ?
		) ready GROUP BY entity_id, library_id
	)
	SELECT head.entity_id, head.library_id, head.first_seq, pending.up_to, pending.attempts
	FROM head CROSS JOIN LATERAL (
		SELECT MAX(seq) AS up_to, MAX(attempts) AS attempts
		FROM performer_identity_checks WHERE entity_id = head.entity_id
	) pending ORDER BY head.first_seq`), deferred, deferred, formatTime(now), formatTime(now), limit)
	if err != nil {
		return 0, fmt.Errorf("read performer identity checks: %w", err)
	}
	type queued struct {
		entityID  string
		libraryID string
		firstSeq  int64
		upTo      int64
		attempts  int
	}
	batch := []queued{}
	for rows.Next() {
		var item queued
		if err := rows.Scan(&item.entityID, &item.libraryID, &item.firstSeq, &item.upTo, &item.attempts); err != nil {
			_ = rows.Close()
			return 0, err
		}
		batch = append(batch, item)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	if err := rows.Err(); err != nil {
		return 0, err
	}

	checked := 0
	fallbackLibraries := map[string]bool{}
	for _, item := range batch {
		if batchContext.Err() != nil {
			break
		}
		if fallbackLibraries[item.libraryID] {
			continue
		}
		now := time.Now().UTC()
		mode, admitted := database.metadataApplyActivity.admit(item.libraryID, now)
		if !admitted {
			continue
		}
		if mode == performerIdentityLockBoundedWait {
			fallbackLibraries[item.libraryID] = true
		}
		checkContext, cancelCheck := context.WithTimeout(ctx, performerIdentityCheckTimeout)
		_, found, checkErr := database.reconcilePerformerIdentity(checkContext, nil, item.entityID, now, mode)
		cancelCheck()

		// The check can have expired, or shutdown can be underway. Give the
		// atomic delete/requeue a fresh deadline so the head does not stick.
		writeContext, cancelWrite := context.WithTimeout(context.WithoutCancel(ctx), performerIdentityQueueWriteTimeout)
		err := database.finishQueuedPerformerIdentityCheck(writeContext, item.entityID, item.firstSeq, item.upTo,
			item.attempts, mode, checkErr)
		cancelWrite()
		if mode == performerIdentityLockBoundedWait {
			database.metadataApplyActivity.finishFallback(item.libraryID, checkErr == nil && found)
		}
		if err != nil {
			return checked, fmt.Errorf("finish queued performer identity check: %w", err)
		}
		if checkErr == nil {
			checked++
		}
	}
	return checked, nil
}

// finishQueuedPerformerIdentityCheck settles the queue after one check. Finishers of one performer
// are serialized, and only the one whose starting row is still queued settles it, so a stale
// worker can neither undo a newer retry nor add a second one. Success removes
// the rows the check covered and keeps any request queued since. Failure replaces every row the
// performer has, including requests queued while it ran, with one retry row that carries the
// count and the delay.
func (database *Database) finishQueuedPerformerIdentityCheck(ctx context.Context, entityID string, firstSeq, upTo int64,
	readAttempts int, mode performerIdentityLockMode, checkErr error) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := tx.ExecContext(ctx, database.bind(`SELECT pg_advisory_xact_lock(hashtextextended(?, 0))`),
		"performer_identity_checks:"+entityID); err != nil {
		return err
	}
	var owned bool
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (SELECT 1 FROM performer_identity_checks
		WHERE entity_id = ? AND seq = ?)`), entityID, firstSeq).Scan(&owned); err != nil {
		return err
	}
	if !owned {
		return nil
	}
	if checkErr == nil {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM performer_identity_checks
			WHERE entity_id = ? AND seq <= ?`), entityID, upTo); err != nil {
			return err
		}
		return tx.Commit()
	}
	var current sql.NullInt64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT MAX(attempts) FROM performer_identity_checks
		WHERE entity_id = ?`), entityID).Scan(&current); err != nil {
		return err
	}
	attempts := max(readAttempts, int(current.Int64))
	now := time.Now().UTC()
	var retryAt string
	if lockNotAvailable(checkErr) {
		// The recovery tick already paces bounded waits. A delay measured
		// after the wait would keep this performer out of the next pass.
		retryAt = formatTime(now)
		if mode != performerIdentityLockBoundedWait {
			retryAt = formatTime(now.Add(performerIdentityBusyDelay))
		}
		slog.Debug("performer identity check will retry", "entity_id", entityID,
			"attempts", attempts, "retry_at", retryAt, "error", checkErr)
	} else {
		attempts = min(attempts+1, performerIdentityMaxAttempts)
		retryAt = formatTime(now.Add(time.Duration(attempts-1) * time.Minute))
		slog.Warn("performer identity check will retry", "entity_id", entityID,
			"attempts", attempts, "retry_at", retryAt, "error", checkErr)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM performer_identity_checks WHERE entity_id = ?`),
		entityID); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO performer_identity_checks
		(entity_id, queued_at, attempts, retry_at) SELECT id, ?, ?, ? FROM catalog_entities WHERE id = ?`),
		formatTime(now), attempts, retryAt, entityID); err != nil {
		return err
	}
	return tx.Commit()
}
