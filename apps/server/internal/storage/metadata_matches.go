package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

const (
	MetadataMatchPending      = "pending"
	MetadataMatchMatched      = "matched"
	MetadataMatchUnmatched    = "unmatched"
	MetadataMatchKeepSeparate = "keep_separate"
)

// Decisions only a studio conflict takes. They are stored as matched and
// keep_separate, so the candidate status vocabulary is unchanged.
const (
	MetadataMatchReplace = "replace"
	MetadataMatchKeep    = "keep"
	// MetadataMatchMerge is the decision only an entity_merge item takes. It
	// is stored as matched.
	MetadataMatchMerge = "merge"
)

// Match Review kinds. A search candidate is an identity: is this provider
// result the entity? The others are scene-data linking items a scene apply
// holds instead of linking: a studio the provider names that
// differs from the scene's studio, and a studio or performer name that two
// or more local entities share.
const (
	MetadataMatchKindIdentity       = "identity"
	MetadataMatchKindStudioConflict = "studio_conflict"
	MetadataMatchKindStudioTie      = "studio_tie"
	MetadataMatchKindPerformerTie   = "performer_tie"
	// MetadataMatchKindEntityMerge proposes merging a local entity into the
	// one holding the provider's current ID after the provider merged their
	// identities upstream. It is listed with the linking kinds.
	MetadataMatchKindEntityMerge = "entity_merge"
	// MetadataMatchKindLinking lists the three linking kinds together.
	MetadataMatchKindLinking = "linking"
)

const metadataMatchColumns = `id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,
	review_status,available,reviewed_by,observed_at,reviewed_at,updated_at,match_kind`

type MetadataMatchCandidate struct {
	ID              string          `json:"id"`
	ProviderID      string          `json:"providerId"`
	LibraryID       string          `json:"libraryId"`
	EntityID        string          `json:"entityId"`
	EntityKind      string          `json:"entityKind"`
	Kind            string          `json:"kind"`
	ExternalID      string          `json:"externalId"`
	MatchedEntityID string          `json:"matchedEntityId,omitempty"`
	DisplayName     string          `json:"displayName"`
	Status          string          `json:"status"`
	Available       bool            `json:"available"`
	ReviewedBy      string          `json:"reviewedBy"`
	EvidenceJSON    json.RawMessage `json:"evidence"`
	ObservedAt      time.Time       `json:"observedAt"`
	UpdatedAt       time.Time       `json:"updatedAt"`
	ReviewedAt      *time.Time      `json:"reviewedAt"`
	// LocalEntities are what a linking item is about on Velvet's side: the
	// scene's current studio for a studio conflict, and the local entities
	// that share the name for a tie. A search candidate has none.
	LocalEntities []MetadataMatchLocalEntity `json:"localEntities,omitempty"`
	// key is the stored external_id: a linking item's provider ID behind its
	// kind, so it never collides with the scene's own search candidates.
	key string
}

// MetadataMatchLocalEntity is a local catalog entity a linking item names.
// SceneCount tells same-name entities apart.
type MetadataMatchLocalEntity struct {
	ID         string            `json:"id"`
	Kind       CatalogEntityKind `json:"kind"`
	Name       string            `json:"name"`
	SceneCount int64             `json:"sceneCount"`
	// LinkSource is where the scene's link to the entity came from, when a
	// scene item's entity is linked to that scene.
	LinkSource *SceneLinkSource `json:"linkSource,omitempty"`
}

type MetadataMatchCandidateInput struct {
	ExternalID, DisplayName string
	EvidenceJSON            json.RawMessage
	Unavailable             bool
}

func (database *Database) UpsertMetadataMatchCandidates(ctx context.Context, providerID, entityID, entityKind string,
	values []MetadataMatchCandidateInput, observedAt time.Time) ([]MetadataMatchCandidate, error) {
	if providerID == "" || entityID == "" || (entityKind != "scene" && !validCatalogEntityKind(CatalogEntityKind(entityKind))) ||
		len(values) == 0 || len(values) > 100 || observedAt.IsZero() {
		return nil, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin metadata match candidates: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	provider, err := database.metadataProviderTx(ctx, tx, providerID)
	if err != nil {
		return nil, err
	}
	libraryID, autoGalleryPull := provider.LibraryID, provider.AutoGalleryPull
	if err := validateMetadataMatchTargetTx(ctx, tx, database, libraryID, entityID, entityKind); err != nil {
		return nil, err
	}
	if provider.RequiresFilm() && !provider.IsTMDBPerson(entityKind) {
		if err := database.requireFilmTx(ctx, tx, entityID); err != nil {
			return nil, err
		}
	}
	seen := map[string]struct{}{}
	for _, value := range values {
		value.ExternalID, value.DisplayName = strings.TrimSpace(value.ExternalID), strings.TrimSpace(value.DisplayName)
		if (provider.IsTMDBPerson(entityKind) && !ValidTMDBPersonID(value.ExternalID)) || value.ExternalID == "" || len(value.ExternalID) > 191 || value.DisplayName == "" || len(value.DisplayName) > 240 ||
			!json.Valid(value.EvidenceJSON) || len(value.EvidenceJSON) > 64<<10 {
			return nil, ErrMetadataClaimInvalid
		}
		if _, duplicate := seen[value.ExternalID]; duplicate {
			return nil, ErrMetadataClaimInvalid
		}
		seen[value.ExternalID] = struct{}{}
		status := MetadataMatchPending
		var existing MetadataMatchCandidate
		err := scanMetadataMatchCandidate(tx.QueryRowContext(ctx, database.bind(`SELECT `+metadataMatchColumns+` FROM metadata_provider_match_candidates
			WHERE provider_id=? AND entity_id=? AND external_id=?`+database.metadataMatchWriteLock()),
			providerID, entityID, value.ExternalID), &existing)
		if errors.Is(err, sql.ErrNoRows) {
			id, idErr := newUUIDv7()
			if idErr != nil {
				return nil, idErr
			}
			_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_match_candidates
				(id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,review_status,
				available,reviewed_by,observed_at,reviewed_at,updated_at) VALUES (?,?,?,?,?,?,?,?,?,?,'',?,NULL,?)`), id,
				providerID, libraryID, entityID, entityKind, value.ExternalID, value.DisplayName, string(value.EvidenceJSON),
				status, !value.Unavailable, formatTime(observedAt), formatTime(observedAt))
			if err != nil {
				return nil, fmt.Errorf("create metadata match candidate: %w", err)
			}
		} else if err != nil {
			return nil, err
		} else {
			if existing.Status == MetadataMatchMatched || existing.Status == MetadataMatchUnmatched ||
				existing.Status == MetadataMatchKeepSeparate {
				status = existing.Status
			}
			_, err = tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET display_name=?,
				evidence_json=?,review_status=?,available=?,observed_at=?,updated_at=? WHERE id=?`), value.DisplayName,
				string(value.EvidenceJSON), status, !value.Unavailable, formatTime(observedAt), formatTime(observedAt), existing.ID)
			if err != nil {
				return nil, fmt.Errorf("refresh metadata match candidate: %w", err)
			}
		}
		if value.Unavailable {
			if existing.ID != "" && existing.Status == MetadataMatchMatched {
				existing.Available = false
				if err := detachMetadataMatchAliasTx(ctx, tx, database, provider, existing); err != nil {
					return nil, err
				}
			}
			if err := deleteMetadataRefreshTargetTx(ctx, tx, database, providerID, entityID); err != nil {
				return nil, err
			}
		} else if status == MetadataMatchMatched && autoGalleryPull {
			if err := upsertMetadataRefreshTargetTx(ctx, tx, database, providerID, libraryID, entityID, observedAt); err != nil {
				return nil, err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit metadata match candidates: %w", err)
	}
	return database.ListMetadataMatchCandidatesOfKind(ctx, providerID, entityID, "", MetadataMatchKindIdentity, 100)
}

// ListMetadataMatchCandidates lists an entity's Match Review items of every
// kind.
func (database *Database) ListMetadataMatchCandidates(ctx context.Context, providerID, entityID, status string,
	limit int) ([]MetadataMatchCandidate, error) {
	return database.ListMetadataMatchCandidatesOfKind(ctx, providerID, entityID, status, "", limit)
}

// ListMetadataMatchCandidatesOfKind lists an entity's Match Review items of
// one kind, of the three linking kinds (MetadataMatchKindLinking), or of
// every kind when kind is empty.
func (database *Database) ListMetadataMatchCandidatesOfKind(ctx context.Context, providerID, entityID, status, kind string,
	limit int) ([]MetadataMatchCandidate, error) {
	if providerID == "" || entityID == "" || limit < 1 || limit > 100 || (status != "" && !validMetadataMatchStatus(status)) {
		return nil, ErrMetadataClaimInvalid
	}
	query := `SELECT ` + metadataMatchColumns + ` FROM metadata_provider_match_candidates candidate
        WHERE provider_id=? AND entity_id=? AND EXISTS(SELECT 1 FROM metadata_providers p
            WHERE p.id=candidate.provider_id AND ((candidate.entity_kind='performer' AND ` + tmdbPluginSQL("p") + `)
            OR ` + metadataEligibleSQL("p", "candidate.entity_id") + `))`
	args := []any{providerID, entityID}
	if status != "" {
		query += ` AND review_status=?`
		args = append(args, status)
	}
	switch kind {
	case "":
	case MetadataMatchKindLinking:
		query += ` AND match_kind<>?`
		args = append(args, MetadataMatchKindIdentity)
	case MetadataMatchKindIdentity, MetadataMatchKindStudioConflict, MetadataMatchKindStudioTie, MetadataMatchKindPerformerTie,
		MetadataMatchKindEntityMerge, MetadataMatchKindPerformerIdentity:
		query += ` AND match_kind=?`
		args = append(args, kind)
	default:
		return nil, ErrMetadataClaimInvalid
	}
	query += ` ORDER BY observed_at DESC,id LIMIT ?`
	args = append(args, limit)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list metadata match candidates: %w", err)
	}
	defer rows.Close()
	result := []MetadataMatchCandidate{}
	for rows.Next() {
		var item MetadataMatchCandidate
		if err := scanMetadataMatchCandidate(rows, &item); err != nil {
			return nil, err
		}
		result = append(result, item)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate metadata match candidates: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close metadata match candidates: %w", err)
	}
	for index := range result {
		if result[index].Kind != MetadataMatchKindIdentity {
			if err := database.describeSceneLinkReview(ctx, &result[index]); err != nil {
				return nil, err
			}
			continue
		}
		var owner string
		var err error
		if result[index].EntityKind == "scene" {
			err = database.sql.QueryRowContext(ctx, database.bind(`SELECT alias.scene_id FROM scene_external_aliases alias
				WHERE alias.library_id=? AND alias.namespace=(SELECT provider_key FROM metadata_providers WHERE id=?)
				AND alias.external_id=?`), result[index].LibraryID, providerID, result[index].ExternalID).Scan(&owner)
		} else {
			err = database.sql.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
				WHERE library_id=? AND namespace=(SELECT CASE WHEN ?='performer' AND `+tmdbPluginSQL("p")+`
					THEN p.provider_key||':person' ELSE p.provider_key END FROM metadata_providers p WHERE p.id=?) AND external_id=?`),
				result[index].LibraryID, result[index].EntityKind, providerID, result[index].ExternalID).Scan(&owner)
		}
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return nil, fmt.Errorf("find metadata match owner: %w", err)
		}
		result[index].MatchedEntityID = owner
	}
	return result, nil
}

func (database *Database) GetMetadataMatchCandidate(ctx context.Context, providerID, candidateID string) (MetadataMatchCandidate, error) {
	if providerID == "" || candidateID == "" {
		return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
	}
	var item MetadataMatchCandidate
	err := scanMetadataMatchCandidate(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+metadataMatchColumns+` FROM metadata_provider_match_candidates WHERE id=? AND provider_id=?`), candidateID,
		providerID), &item)
	if errors.Is(err, sql.ErrNoRows) {
		return MetadataMatchCandidate{}, ErrMetadataMatchNotFound
	}
	return item, err
}

// GetMetadataMatchDecision preserves operator rejections independently of provider
// availability. Unavailable candidates cannot supply a positive approval.
func (database *Database) GetMetadataMatchDecision(ctx context.Context, providerID, entityID, externalID string) (string, error) {
	return database.metadataMatchDecision(ctx, database.sql, providerID, entityID, externalID, false)
}

func (database *Database) metadataMatchDecision(ctx context.Context, querier interface {
	QueryRowContext(context.Context, string, ...any) *sql.Row
}, providerID, entityID, externalID string, lockCandidate bool) (string, error) {
	if providerID == "" || entityID == "" || strings.TrimSpace(externalID) == "" {
		return "", ErrMetadataClaimInvalid
	}
	var status string
	var available bool
	lock := ""
	if lockCandidate {
		lock = database.metadataMatchWriteLock()
	}
	err := querier.QueryRowContext(ctx, database.bind(`SELECT review_status,available FROM metadata_provider_match_candidates
		WHERE provider_id=? AND entity_id=? AND external_id=?`+lock), providerID, entityID, strings.TrimSpace(externalID)).Scan(&status, &available)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("get metadata match decision: %w", err)
	}
	if !available && status != MetadataMatchUnmatched && status != MetadataMatchKeepSeparate {
		return "", nil
	}
	return status, nil
}

// MetadataMatchDecisionParams is an operator's decision on one Match Review
// item. EntityID names the local entity a studio or performer tie is
// resolved to; no other decision takes one.
type MetadataMatchDecisionParams struct {
	ProviderID, CandidateID, Decision, EntityID, Actor string
	// Shown is what Match Review showed of a performer Move ID card, or nil.
	Shown *PerformerProposalShown
}

// ReviewMetadataMatchCandidate decides an item without naming a local entity.
func (database *Database) ReviewMetadataMatchCandidate(ctx context.Context, providerID, candidateID, decision, actor string) (MetadataMatchCandidate, error) {
	return database.DecideMetadataMatchCandidate(ctx, MetadataMatchDecisionParams{ProviderID: providerID,
		CandidateID: candidateID, Decision: decision, Actor: actor})
}

// DecideMetadataMatchCandidate records an operator's decision. A search
// candidate takes matched, unmatched or keep_separate; a studio conflict
// takes replace or keep; a tie takes matched with the chosen local entity,
// unmatched or keep_separate (see decideSceneLinkReviewTx).
func (database *Database) DecideMetadataMatchCandidate(ctx context.Context,
	params MetadataMatchDecisionParams) (MetadataMatchCandidate, error) {
	providerID, candidateID := params.ProviderID, params.CandidateID
	decision, actor := strings.TrimSpace(params.Decision), strings.TrimSpace(params.Actor)
	entityID := strings.TrimSpace(params.EntityID)
	if providerID == "" || candidateID == "" || actor == "" || len(actor) > 191 {
		return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataMatchCandidate{}, fmt.Errorf("begin metadata match review: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// Lock order: the library's identity lock, then candidates. A scene
	// apply takes them in the same order, so a review and an apply on
	// PostgreSQL wait for each other instead of deadlocking.
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM metadata_provider_match_candidates
		WHERE id=? AND provider_id=?`), candidateID, providerID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
		}
		return MetadataMatchCandidate{}, fmt.Errorf("find metadata match library: %w", err)
	}
	if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
		return MetadataMatchCandidate{}, err
	}
	var item MetadataMatchCandidate
	if err := scanMetadataMatchCandidate(tx.QueryRowContext(ctx, database.bind(`SELECT `+metadataMatchColumns+` FROM metadata_provider_match_candidates WHERE id=? AND provider_id=?`+database.metadataMatchWriteLock()), candidateID,
		providerID), &item); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
		}
		return MetadataMatchCandidate{}, err
	}
	provider, err := database.metadataProviderTx(ctx, tx, providerID)
	if err != nil {
		return MetadataMatchCandidate{}, err
	}
	if decision == MetadataMatchMatched || decision == MetadataMatchReplace {
		if provider.IsTMDBPerson(item.EntityKind) {
			if item.Kind == MetadataMatchKindIdentity && !ValidTMDBPersonID(item.ExternalID) {
				return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
			}
		} else if provider.RequiresFilm() {
			if err := database.requireFilmTx(ctx, tx, item.EntityID); err != nil {
				return MetadataMatchCandidate{}, err
			}
		}
	}
	if params.Shown != nil && item.Kind != MetadataMatchKindPerformerIdentity {
		return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
	}
	if item.Kind != MetadataMatchKindIdentity {
		decide := database.decideSceneLinkReviewTx
		if item.Kind == MetadataMatchKindPerformerIdentity {
			decide = func(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate, decision, entityID,
				actor string) (string, error) {
				return database.decidePerformerIdentityReviewTx(ctx, tx, item, decision, entityID, actor, params.Shown)
			}
		}
		status, err := decide(ctx, tx, item, decision, entityID, actor)
		// A Move ID that moved some IDs and left those that stay keeps its moves.
		if stays := (*PerformerProviderIDsStayError)(nil); errors.As(err, &stays) && stays.committed {
			if err := tx.Commit(); err != nil {
				return MetadataMatchCandidate{}, fmt.Errorf("commit metadata match review: %w", err)
			}
			return MetadataMatchCandidate{}, stays
		}
		if errors.Is(err, errSceneLinkStale) {
			if err := tx.Commit(); err != nil {
				return MetadataMatchCandidate{}, fmt.Errorf("commit stale metadata match review: %w", err)
			}
			return MetadataMatchCandidate{}, ErrMetadataMatchStale
		}
		if err != nil {
			return MetadataMatchCandidate{}, err
		}
		if err := tx.Commit(); err != nil {
			return MetadataMatchCandidate{}, fmt.Errorf("commit metadata match review: %w", err)
		}
		return database.reviewedMetadataMatchCandidate(ctx, item, status)
	}
	if entityID != "" ||
		(decision != MetadataMatchMatched && decision != MetadataMatchUnmatched && decision != MetadataMatchKeepSeparate) {
		return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
	}
	if decision == MetadataMatchMatched && !item.Available {
		return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
	}
	namespace, refreshPolicy := provider.IdentityNamespace(item.EntityKind), provider.RefreshPolicy
	now := time.Now().UTC()
	switch {
	case decision == MetadataMatchMatched && item.EntityKind == "scene":
		if err := database.acceptSceneMetadataMatchTx(ctx, tx, namespace, item, refreshPolicy, now, false); err != nil {
			return MetadataMatchCandidate{}, err
		}
	case decision == MetadataMatchMatched:
		if provider.IsTMDBPerson(item.EntityKind) {
			// Under the library identity lock, allow a reviewer to select one
			// existing link on a legacy pair. Never add a conflicting link or
			// approve two different people for the same connection.
			var conflict bool
			if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS (
				SELECT 1 FROM catalog_entity_aliases a
				WHERE a.entity_id=? AND a.external_id<>? AND `+tmdbPersonAliasSQL("a")+`
				AND (NOT EXISTS (SELECT 1 FROM catalog_entity_aliases own WHERE own.entity_id=a.entity_id
					AND own.namespace=? AND own.external_id=? AND own.retired_into='')
				OR EXISTS (SELECT 1 FROM metadata_provider_match_candidates m WHERE m.provider_id=?
					AND m.entity_id=a.entity_id AND m.external_id=a.external_id AND m.match_kind='identity'
					AND m.review_status='matched' AND m.available)))`),
				item.EntityID, item.ExternalID, namespace, item.ExternalID, provider.ID).Scan(&conflict); err != nil {
				return MetadataMatchCandidate{}, fmt.Errorf("check linked TMDB person: %w", err)
			}
			if conflict {
				return MetadataMatchCandidate{}, ErrTMDBPersonConflict
			}
		}
		if err := attachMetadataMatchAliasTx(ctx, tx, database, namespace, item); err != nil {
			return MetadataMatchCandidate{}, err
		}
		if provider.IsTMDBPerson(item.EntityKind) {
			err = queueMetadataApplyRunTx(ctx, tx, database, item.ProviderID, item.LibraryID, item.EntityID, refreshPolicy, now)
		} else if provider.AutoGalleryPull {
			err = upsertMetadataRefreshTargetTx(ctx, tx, database, item.ProviderID, item.LibraryID, item.EntityID, now)
		} else {
			err = deleteMetadataRefreshTargetTx(ctx, tx, database, item.ProviderID, item.EntityID)
		}
		if err != nil {
			return MetadataMatchCandidate{}, err
		}
	default:
		if item.EntityKind == "scene" {
			if _, err := database.detachSceneMetadataMatchTx(ctx, tx, namespace, item, sceneMatchRetraction{}); err != nil {
				return MetadataMatchCandidate{}, err
			}
			refreshSceneID, err := database.canonicalSceneIDTx(ctx, tx, item.EntityID)
			if err != nil {
				return MetadataMatchCandidate{}, err
			}
			if err := deleteMetadataRefreshTargetTx(ctx, tx, database, item.ProviderID, refreshSceneID); err != nil {
				return MetadataMatchCandidate{}, err
			}
		} else if err = detachMetadataMatchAliasTx(ctx, tx, database, provider, item); err == nil {
			err = deleteMetadataRefreshTargetTx(ctx, tx, database, item.ProviderID, item.EntityID)
		}
		if err != nil {
			return MetadataMatchCandidate{}, err
		}
	}
	if item.EntityKind == "scene" {
		sceneID, err := database.canonicalSceneIDTx(ctx, tx, item.EntityID)
		if err != nil {
			return MetadataMatchCandidate{}, err
		}
		if err := database.markSceneIdentityEditedTx(ctx, tx, sceneID); err != nil {
			return MetadataMatchCandidate{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status=?,
		reviewed_by=?,reviewed_at=?,updated_at=? WHERE id=?`), decision, actor, formatTime(now), formatTime(now), item.ID); err != nil {
		return MetadataMatchCandidate{}, fmt.Errorf("review metadata match candidate: %w", err)
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: item.ProviderID,
		LibraryID: item.LibraryID, EntityID: item.EntityID, Action: "match_reviewed", Actor: actor,
		DetailJSON: mustMetadataJSON(map[string]any{"candidateId": item.ID, "externalId": item.ExternalID,
			"decision": decision}), OccurredAt: now}); err != nil {
		return MetadataMatchCandidate{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata",
		json.RawMessage(`{"operation":"metadata_match_reviewed"}`)); err != nil {
		return MetadataMatchCandidate{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetadataMatchCandidate{}, fmt.Errorf("commit metadata match review: %w", err)
	}
	return database.reviewedMetadataMatchCandidate(ctx, item, decision)
}

// reviewedMetadataMatchCandidate reads a decided item back in its listed
// shape.
func (database *Database) reviewedMetadataMatchCandidate(ctx context.Context, item MetadataMatchCandidate,
	status string) (MetadataMatchCandidate, error) {
	items, err := database.ListMetadataMatchCandidatesOfKind(ctx, item.ProviderID, item.EntityID, status, item.Kind, 100)
	if err != nil {
		return MetadataMatchCandidate{}, err
	}
	for _, candidate := range items {
		if candidate.ID == item.ID {
			return candidate, nil
		}
	}
	// A performer identity decision's merge may have moved the item to the merge's survivor:
	// it is read by its ID.
	var moved MetadataMatchCandidate
	if err := scanMetadataMatchCandidate(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+metadataMatchColumns+
		` FROM metadata_provider_match_candidates WHERE id = ? AND review_status = ?`), item.ID, status), &moved); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetadataMatchCandidate{}, ErrMetadataClaimInvalid
		}
		return MetadataMatchCandidate{}, err
	}
	// A redirected film may no longer have a location that qualifies it for
	// the provider list. Return the surviving ID for the follow-up import.
	if moved.EntityKind == "scene" && moved.Kind == MetadataMatchKindIdentity && status == MetadataMatchMatched {
		owner, err := database.canonicalSceneID(ctx, moved.EntityID)
		if err != nil {
			return MetadataMatchCandidate{}, err
		}
		moved.MatchedEntityID = owner
	}
	return moved, nil
}

// queueMetadataApplyRunTx makes the provider's refresh of a target due now, so
// the scheduler runs it. An on-interest provider skips recurring refreshes,
// so there it is an interest refresh.
func queueMetadataApplyRunTx(ctx context.Context, tx *sql.Tx, database *Database, providerID, libraryID, entityID,
	refreshPolicy string, now time.Time) error {
	if refreshPolicy != MetadataRefreshPolicyOnInterest {
		return upsertMetadataRefreshTargetTx(ctx, tx, database, providerID, libraryID, entityID, now)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_refresh_targets
		(provider_id,library_id,entity_id,next_refresh_at,updated_at,purpose) VALUES (?,?,?,?,?,'interest')
		ON CONFLICT (provider_id,entity_id) DO UPDATE SET library_id=excluded.library_id,
		next_refresh_at=excluded.next_refresh_at,updated_at=excluded.updated_at,purpose='interest'`),
		providerID, libraryID, entityID, formatTime(now), formatTime(now)); err != nil {
		return fmt.Errorf("queue metadata apply run: %w", err)
	}
	return nil
}

// Candidate writers lock before alias/refresh writes so a review cannot delete
// an absent alias and then wait behind its insertion, or lose its status to a
// refresh that read an older decision.
func (database *Database) metadataMatchWriteLock() string {
	return " FOR UPDATE"
}

func validateMetadataMatchTargetTx(ctx context.Context, tx *sql.Tx, database *Database, libraryID, entityID, kind string) error {
	query := `SELECT library_id FROM catalog_entities WHERE id=? AND kind=?`
	if kind == "scene" {
		query = `SELECT library_id FROM scenes WHERE id=? AND 'scene'=?`
	}
	var owner string
	if err := tx.QueryRowContext(ctx, database.bind(query), entityID, kind).Scan(&owner); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrMetadataClaimInvalid
		}
		return fmt.Errorf("find metadata match target: %w", err)
	}
	if owner != libraryID {
		return ErrMetadataClaimInvalid
	}
	return nil
}

// acceptSceneMetadataMatchTx attaches a scene identity and makes the provider
// apply its claims and artwork. An on-interest provider uses an interest run.
func (database *Database) acceptSceneMetadataMatchTx(ctx context.Context, tx *sql.Tx, namespace string,
	item MetadataMatchCandidate, refreshPolicy string, now time.Time, allowLibraryCopy bool) error {
	mode := sceneAliasDirect
	if allowLibraryCopy {
		mode = sceneAliasTransfer
	}
	sceneID, err := database.attachSceneIdentityWithTimeTx(ctx, tx, namespace, item.ExternalID, item.EntityID, now, mode)
	if err != nil || item.ProviderID == "" {
		return err
	}
	return queueMetadataApplyRunTx(ctx, tx, database, item.ProviderID, item.LibraryID, sceneID, refreshPolicy, now)
}

func attachMetadataMatchAliasTx(ctx context.Context, tx *sql.Tx, database *Database, namespace string, item MetadataMatchCandidate) error {
	result, err := tx.ExecContext(ctx, database.bind(metadataAliasInsertStatement(
		"catalog_entity_aliases", "library_id,namespace,external_id,entity_id,created_at")), item.LibraryID, namespace,
		item.ExternalID, item.EntityID, formatTime(time.Now().UTC()))
	if err != nil {
		return fmt.Errorf("attach entity metadata match: %w", err)
	}
	inserted, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("inspect entity metadata match: %w", err)
	}
	if inserted == 0 {
		var owner string
		if queryErr := tx.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
			WHERE library_id=? AND namespace=? AND external_id=?`), item.LibraryID, namespace, item.ExternalID).Scan(&owner); queryErr != nil || owner != item.EntityID {
			if queryErr == nil && owner != item.EntityID {
				return ErrMetadataMatchOwned
			}
			return ErrMetadataClaimInvalid
		}
	}
	return nil
}

func metadataAliasInsertStatement(table, columns string) string {
	verb, suffix := "INSERT", " ON CONFLICT DO NOTHING"
	placeholders := strings.Repeat("?,", strings.Count(columns, ",")) + "?"
	return fmt.Sprintf("%s INTO %s (%s) VALUES (%s)%s", verb, table, columns, placeholders, suffix)
}

func detachMetadataMatchAliasTx(ctx context.Context, tx *sql.Tx, database *Database, provider MetadataProvider, item MetadataMatchCandidate) error {
	namespace := provider.IdentityNamespace(item.EntityKind)
	result, err := tx.ExecContext(ctx, database.bind(`DELETE FROM catalog_entity_aliases
		WHERE library_id=? AND namespace=? AND external_id=? AND entity_id=?`),
		item.LibraryID, namespace, item.ExternalID, item.EntityID)
	if err != nil {
		return fmt.Errorf("detach entity metadata match alias: %w", err)
	}
	if !provider.IsTMDBPerson(item.EntityKind) {
		return nil
	}
	removed, err := result.RowsAffected()
	if err != nil || removed == 0 {
		return err
	}
	// Claims are attributed to the connection, not individual IDs. Only
	// retract them when this was the last active person link for that key.
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM relational_metadata_claims
		WHERE entity_id=? AND provider=? AND NOT EXISTS (SELECT 1 FROM catalog_entity_aliases
			WHERE entity_id=? AND namespace=? AND retired_into='')`), item.EntityID, provider.Key, item.EntityID, namespace); err != nil {
		return fmt.Errorf("retract TMDB person claims: %w", err)
	}
	return database.queuePerformerIdentityChecksTx(ctx, tx, time.Now().UTC(), item.EntityID)
}

func scanMetadataMatchCandidate(scanner interface{ Scan(...any) error }, item *MetadataMatchCandidate, extra ...any) error {
	var evidence, observed, updated string
	var reviewedAt sql.NullString
	destinations := []any{&item.ID, &item.ProviderID, &item.LibraryID, &item.EntityID, &item.EntityKind,
		&item.ExternalID, &item.DisplayName, &evidence, &item.Status, &item.Available, &item.ReviewedBy, &observed, &reviewedAt,
		&updated, &item.Kind}
	if err := scanner.Scan(append(destinations, extra...)...); err != nil {
		return err
	}
	item.key = item.ExternalID
	if item.Kind != MetadataMatchKindIdentity {
		item.ExternalID = strings.TrimPrefix(item.ExternalID, item.Kind+":")
	}
	item.EvidenceJSON = json.RawMessage(evidence)
	var err error
	if item.ObservedAt, err = parseTime(observed); err != nil {
		return err
	}
	if item.UpdatedAt, err = parseTime(updated); err != nil {
		return err
	}
	if reviewedAt.Valid {
		parsed, parseErr := parseTime(reviewedAt.String)
		if parseErr != nil {
			return parseErr
		}
		item.ReviewedAt = &parsed
	}
	return nil
}

func validMetadataMatchStatus(status string) bool {
	return status == MetadataMatchPending || status == MetadataMatchMatched || status == MetadataMatchUnmatched ||
		status == MetadataMatchKeepSeparate
}
