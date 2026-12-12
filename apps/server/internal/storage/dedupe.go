package storage

import (
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
)

var (
	ErrDedupeCandidateNotFound = errors.New("dedupe candidate not found")
	ErrInvalidDedupeCandidate  = errors.New("invalid dedupe candidate")
	ErrInvalidDedupeDecision   = errors.New("invalid dedupe decision")
	ErrDedupeReviewConflict    = errors.New("dedupe review conflict")
)

type DedupeRelationship string

const (
	DedupeRelationshipExactBytes      DedupeRelationship = "exact_bytes"
	DedupeRelationshipLikelyRemux     DedupeRelationship = "likely_remux"
	DedupeRelationshipAlternateEncode DedupeRelationship = "alternate_encode"
	DedupeRelationshipLogicalScene    DedupeRelationship = "logical_scene"
	DedupeRelationshipEdition         DedupeRelationship = "edition"
	DedupeRelationshipPartialOverlap  DedupeRelationship = "partial_overlap"
	DedupeRelationshipUnrelated       DedupeRelationship = "unrelated"
)

type DedupeEvidenceKind string

const (
	DedupeEvidenceExactBytes         DedupeEvidenceKind = "exact_bytes"
	DedupeEvidenceStreamIdentity     DedupeEvidenceKind = "stream_identity"
	DedupeEvidencePerceptualVideo    DedupeEvidenceKind = "perceptual_video"
	DedupeEvidenceAudioFingerprint   DedupeEvidenceKind = "audio_fingerprint"
	DedupeEvidenceTimelineAlignment  DedupeEvidenceKind = "timeline_alignment"
	DedupeEvidenceProviderIdentity   DedupeEvidenceKind = "provider_identity"
	DedupeEvidenceNormalizedMetadata DedupeEvidenceKind = "normalized_metadata"
	DedupeEvidenceTechnicalMetadata  DedupeEvidenceKind = "technical_metadata"
	DedupeEvidenceSegmentOverlap     DedupeEvidenceKind = "segment_overlap"
)

type DedupeReviewStatus string

const (
	DedupeReviewPending      DedupeReviewStatus = "pending"
	DedupeReviewAccepted     DedupeReviewStatus = "accepted"
	DedupeReviewRejected     DedupeReviewStatus = "rejected"
	DedupeReviewKeepSeparate DedupeReviewStatus = "keep_separate"
	DedupeReviewDeferred     DedupeReviewStatus = "deferred"
	DedupeReviewClassified   DedupeReviewStatus = "classified"
)

type DedupeDecision string

const (
	DedupeDecisionAccept       DedupeDecision = "accept"
	DedupeDecisionReject       DedupeDecision = "reject"
	DedupeDecisionKeepSeparate DedupeDecision = "keep_separate"
	DedupeDecisionDefer        DedupeDecision = "defer"
	DedupeDecisionClassify     DedupeDecision = "classify"
)

type DedupeEvidenceInput struct {
	Kind             DedupeEvidenceKind
	Algorithm        string
	AlgorithmVersion string
	Score            float64
	ObservationsJSON json.RawMessage
	ObservedAt       time.Time
}

type DedupeEvidence struct {
	ID               string             `json:"id"`
	CandidateID      string             `json:"candidateId"`
	Kind             DedupeEvidenceKind `json:"kind"`
	Algorithm        string             `json:"algorithm"`
	AlgorithmVersion string             `json:"algorithmVersion"`
	Score            float64            `json:"score"`
	ObservationsJSON json.RawMessage    `json:"observations"`
	ObservedAt       time.Time          `json:"observedAt"`
	CreatedAt        time.Time          `json:"createdAt"`
}

type DedupeCandidate struct {
	ID                    string             `json:"id"`
	LibraryID             string             `json:"libraryId"`
	LeftSceneID           string             `json:"leftSceneId"`
	RightSceneID          string             `json:"rightSceneId"`
	SuggestedRelationship DedupeRelationship `json:"suggestedRelationship"`
	Score                 float64            `json:"score"`
	EvidenceRevision      int64              `json:"evidenceRevision"`
	ReviewStatus          DedupeReviewStatus `json:"reviewStatus"`
	Classification        DedupeRelationship `json:"classification"`
	ReviewedRevision      int64              `json:"reviewedRevision"`
	UpdatedUnixNano       int64              `json:"updatedUnixNano"`
	CreatedAt             time.Time          `json:"createdAt"`
	UpdatedAt             time.Time          `json:"updatedAt"`
	Evidence              []DedupeEvidence   `json:"evidence"`
}

type UpsertDedupeCandidateParams struct {
	LibraryID             string
	LeftSceneID           string
	RightSceneID          string
	SuggestedRelationship DedupeRelationship
	Score                 float64
	Evidence              []DedupeEvidenceInput
}

type ListDedupeCandidatesParams struct {
	LibraryID            string
	Status               DedupeReviewStatus
	AfterUpdatedUnixNano int64
	AfterID              string
	HasCursor            bool
	Limit                int
}

type DedupeCandidatePage struct {
	Items   []DedupeCandidate
	HasMore bool
}

type ReviewDedupeCandidateParams struct {
	Decision                 DedupeDecision
	Classification           DedupeRelationship
	EvidenceRevision         int64
	ExpectedReviewedRevision int64
	Actor                    string
	Reason                   string
}

type DedupeDecisionEvent struct {
	ID               string             `json:"id"`
	CandidateID      string             `json:"candidateId"`
	LibraryID        string             `json:"libraryId"`
	LeftSceneID      string             `json:"leftSceneId"`
	RightSceneID     string             `json:"rightSceneId"`
	Decision         DedupeDecision     `json:"decision"`
	Classification   DedupeRelationship `json:"classification"`
	Actor            string             `json:"actor"`
	Reason           string             `json:"reason"`
	EvidenceRevision int64              `json:"evidenceRevision"`
	CreatedAt        time.Time          `json:"createdAt"`
}

type DedupeRenditionSignature struct {
	BlobID     string
	SHA256     string
	Container  string
	VideoCodec string
	AudioCodec string
	Width      int64
	Height     int64
	DurationMS int64
	OSHash     string
	MD5        string
	// PHashes holds the rendition's pHash of each supported recipe it has,
	// preferred recipe first.
	PHashes []DedupePHash
}

// DedupePHash is one stored pHash and the recipe version that computed it.
type DedupePHash struct {
	Version string
	Value   string
}

type DedupeSceneSignature struct {
	Film       bool
	SceneID    string
	LibraryID  string
	Title      string
	Renditions []DedupeRenditionSignature
}

func (database *Database) ListDedupeSceneSignatures(ctx context.Context, libraryID string, limit int) ([]DedupeSceneSignature, error) {
	return database.listDedupeSignatures(ctx, libraryID, limit, false)
}

func (database *Database) ListFilmSignatures(ctx context.Context, libraryID string, limit int) ([]DedupeSceneSignature, error) {
	return database.listDedupeSignatures(ctx, libraryID, limit, true)
}

func (database *Database) listDedupeSignatures(ctx context.Context, libraryID string, limit int, films bool) ([]DedupeSceneSignature, error) {
	libraryID = strings.TrimSpace(libraryID)
	if libraryID == "" || limit < 1 || limit > 5_001 {
		return nil, fmt.Errorf("%w: library and limit from 1 to 5001 are required", ErrInvalidDedupeCandidate)
	}
	recipes := SupportedPHashRecipes()
	phashColumns := make([]string, 0, len(recipes))
	args := make([]any, 0, len(recipes)+2)
	// Only usable values are compared: an older recipe's value stops standing
	// in once the blob's preferred work concluded (see usablePHashRowFilter).
	usable, usableArgs := usablePHashRowFilter("dedupe_phash")
	for _, recipe := range recipes {
		phashColumns = append(phashColumns, `COALESCE((SELECT dedupe_phash.fingerprint_value FROM media_fingerprints dedupe_phash
			WHERE dedupe_phash.blob_id=renditions.blob_id AND dedupe_phash.algorithm_version=? AND `+usable+` LIMIT 1),'')`)
		args = append(append(args, recipe.AlgorithmVersion), usableArgs...)
	}
	keys := `SELECT id FROM scenes s WHERE library_id = ?
 AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=s.id)
 ORDER BY created_at, id LIMIT ?`
	if films {
		keys = `SELECT candidate.id FROM scenes candidate ` + sceneCopyTypesJoin + `
 WHERE candidate.library_id=? AND COALESCE(candidate.content_type_override,copies.kind)='film'
 AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=candidate.id)
 ORDER BY candidate.created_at,candidate.id LIMIT ?`
		args = append(args, libraryID)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT scenes.id, scenes.library_id, scenes.title,
		renditions.blob_id, media_blobs.sha256, renditions.container, renditions.video_codec,
		renditions.audio_codec, renditions.width, renditions.height, renditions.duration_ms,
		COALESCE((SELECT fingerprint_value FROM media_fingerprints WHERE blob_id=renditions.blob_id AND algorithm='oshash' AND algorithm_version='opensubtitles-v1' LIMIT 1),''),
		COALESCE((SELECT fingerprint_value FROM media_fingerprints WHERE blob_id=renditions.blob_id AND algorithm='md5' AND algorithm_version='rfc1321-v1' LIMIT 1),''),
		`+strings.Join(phashColumns, ",\n\t\t")+`
		FROM scenes
		JOIN editions ON editions.scene_id = scenes.id
		JOIN presentations ON presentations.edition_id = editions.id
		JOIN renditions ON renditions.presentation_id = presentations.id
		JOIN media_blobs ON media_blobs.id = renditions.blob_id
		WHERE scenes.id IN (`+keys+`)
		ORDER BY scenes.created_at, scenes.id, editions.position, presentations.position, renditions.position,
		renditions.id`), append(args, libraryID, limit)...)
	if err != nil {
		return nil, fmt.Errorf("list dedupe scene signatures: %w", err)
	}
	defer rows.Close()
	result := make([]DedupeSceneSignature, 0)
	byID := make(map[string]int)
	for rows.Next() {
		var sceneID, rowLibraryID, title string
		var rendition DedupeRenditionSignature
		phashes := make([]string, len(recipes))
		destinations := []any{&sceneID, &rowLibraryID, &title, &rendition.BlobID, &rendition.SHA256,
			&rendition.Container, &rendition.VideoCodec, &rendition.AudioCodec, &rendition.Width,
			&rendition.Height, &rendition.DurationMS, &rendition.OSHash, &rendition.MD5}
		for index := range phashes {
			destinations = append(destinations, &phashes[index])
		}
		if err := rows.Scan(destinations...); err != nil {
			return nil, fmt.Errorf("scan dedupe scene signature: %w", err)
		}
		for index, value := range phashes {
			if value != "" {
				rendition.PHashes = append(rendition.PHashes, DedupePHash{Version: recipes[index].AlgorithmVersion, Value: value})
			}
		}
		index, found := byID[sceneID]
		if !found {
			index = len(result)
			byID[sceneID] = index
			result = append(result, DedupeSceneSignature{Film: films, SceneID: sceneID, LibraryID: rowLibraryID, Title: title})
		}
		result[index].Renditions = append(result[index].Renditions, rendition)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dedupe scene signatures: %w", err)
	}
	return result, nil
}

func (database *Database) UpsertDedupeCandidate(ctx context.Context, params UpsertDedupeCandidateParams) (DedupeCandidate, error) {
	params.LibraryID = strings.TrimSpace(params.LibraryID)
	params.LeftSceneID = strings.TrimSpace(params.LeftSceneID)
	params.RightSceneID = strings.TrimSpace(params.RightSceneID)
	if params.LeftSceneID > params.RightSceneID {
		params.LeftSceneID, params.RightSceneID = params.RightSceneID, params.LeftSceneID
	}
	inputs, keys, err := validateDedupeCandidate(params)
	if err != nil {
		return DedupeCandidate{}, err
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return DedupeCandidate{}, fmt.Errorf("begin dedupe candidate upsert: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	var sceneCount int
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scenes
		WHERE library_id = ? AND id IN (?, ?)`), params.LibraryID, params.LeftSceneID, params.RightSceneID).Scan(&sceneCount); err != nil {
		return DedupeCandidate{}, fmt.Errorf("validate dedupe candidate scenes: %w", err)
	}
	if sceneCount != 2 {
		return DedupeCandidate{}, fmt.Errorf("%w: both scenes must belong to the selected library", ErrInvalidDedupeCandidate)
	}

	candidate, found, err := getDedupeCandidateTx(ctx, database, transaction, params.LibraryID, params.LeftSceneID, params.RightSceneID)
	if err != nil {
		return DedupeCandidate{}, err
	}
	now := time.Now().UTC()
	if !found {
		candidate.ID, err = newUUIDv7()
		if err != nil {
			return DedupeCandidate{}, fmt.Errorf("create dedupe candidate identifier: %w", err)
		}
		candidate.LibraryID, candidate.LeftSceneID, candidate.RightSceneID = params.LibraryID, params.LeftSceneID, params.RightSceneID
		candidate.ReviewStatus, candidate.CreatedAt = DedupeReviewPending, now
		if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO dedupe_candidates
			(id, library_id, left_scene_id, right_scene_id, suggested_relationship, score, evidence_revision,
			review_status, classification, reviewed_revision, updated_unix_nano, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), candidate.ID, candidate.LibraryID,
			candidate.LeftSceneID, candidate.RightSceneID, params.SuggestedRelationship, params.Score, 0,
			DedupeReviewPending, "", 0, now.UnixNano(), formatTime(now), formatTime(now)); err != nil {
			return DedupeCandidate{}, fmt.Errorf("create dedupe candidate: %w", err)
		}
	}
	materiallyChanged := !found || candidate.SuggestedRelationship != params.SuggestedRelationship || candidate.Score != params.Score
	var evidenceCount int
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM dedupe_evidence
		WHERE candidate_id = ?`), candidate.ID).Scan(&evidenceCount); err != nil {
		return DedupeCandidate{}, fmt.Errorf("count dedupe evidence: %w", err)
	}
	for index, input := range inputs {
		var exists int
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM dedupe_evidence
			WHERE candidate_id = ? AND evidence_key = ?`), candidate.ID, keys[index]).Scan(&exists); err != nil {
			return DedupeCandidate{}, fmt.Errorf("check dedupe evidence: %w", err)
		}
		if exists != 0 {
			continue
		}
		if evidenceCount >= 50 {
			return DedupeCandidate{}, fmt.Errorf("%w: a candidate cannot retain more than 50 evidence observations", ErrInvalidDedupeCandidate)
		}
		evidenceID, err := newUUIDv7()
		if err != nil {
			return DedupeCandidate{}, fmt.Errorf("create dedupe evidence identifier: %w", err)
		}
		if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO dedupe_evidence
			(id, candidate_id, evidence_key, kind, algorithm, algorithm_version, score, observations_json,
			observed_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), evidenceID, candidate.ID,
			keys[index], input.Kind, input.Algorithm, input.AlgorithmVersion, input.Score,
			string(input.ObservationsJSON), formatTime(input.ObservedAt), formatTime(now)); err != nil {
			return DedupeCandidate{}, fmt.Errorf("append dedupe evidence: %w", err)
		}
		materiallyChanged = true
		evidenceCount++
	}
	if materiallyChanged {
		candidate.EvidenceRevision++
		candidate.ReviewStatus, candidate.Classification = DedupeReviewPending, ""
		candidate.SuggestedRelationship, candidate.Score, candidate.UpdatedAt = params.SuggestedRelationship, params.Score, now
		candidate.UpdatedUnixNano = now.UnixNano()
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE dedupe_candidates SET
			suggested_relationship = ?, score = ?, evidence_revision = ?, review_status = ?, classification = ?,
			updated_unix_nano = ?, updated_at = ? WHERE id = ?`), candidate.SuggestedRelationship, candidate.Score,
			candidate.EvidenceRevision, candidate.ReviewStatus, candidate.Classification, candidate.UpdatedUnixNano,
			formatTime(now), candidate.ID); err != nil {
			return DedupeCandidate{}, fmt.Errorf("update dedupe candidate: %w", err)
		}
	}
	evidence, err := listDedupeEvidence(ctx, database, transaction, []string{candidate.ID})
	if err != nil {
		return DedupeCandidate{}, err
	}
	candidate.Evidence = evidence[candidate.ID]
	if materiallyChanged {
		if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.dedupe", json.RawMessage(`{"operation":"candidate_updated"}`)); err != nil {
			return DedupeCandidate{}, err
		}
	}
	if err := transaction.Commit(); err != nil {
		return DedupeCandidate{}, fmt.Errorf("commit dedupe candidate upsert: %w", err)
	}
	return candidate, nil
}

func (database *Database) GetDedupeCandidate(ctx context.Context, id string) (DedupeCandidate, error) {
	candidate, err := scanDedupeCandidate(database.sql.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		left_scene_id, right_scene_id, suggested_relationship, score, evidence_revision, review_status,
		classification, reviewed_revision, updated_unix_nano, created_at, updated_at FROM dedupe_candidates WHERE id = ?`), strings.TrimSpace(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return DedupeCandidate{}, ErrDedupeCandidateNotFound
	}
	if err != nil {
		return DedupeCandidate{}, fmt.Errorf("get dedupe candidate: %w", err)
	}
	evidence, err := listDedupeEvidence(ctx, database, database.sql, []string{candidate.ID})
	if err != nil {
		return DedupeCandidate{}, err
	}
	candidate.Evidence = evidence[candidate.ID]
	return candidate, nil
}

func (database *Database) ListDedupeCandidates(ctx context.Context, params ListDedupeCandidatesParams) ([]DedupeCandidate, error) {
	page, err := database.ListDedupeCandidatesPage(ctx, params)
	return page.Items, err
}

func (database *Database) ListDedupeCandidatesPage(ctx context.Context, params ListDedupeCandidatesParams) (DedupeCandidatePage, error) {
	params.LibraryID = strings.TrimSpace(params.LibraryID)
	if params.LibraryID == "" || params.Limit < 1 || params.Limit > 20 ||
		(params.Status != "" && !validDedupeReviewStatus(params.Status)) ||
		(params.HasCursor && (params.AfterUpdatedUnixNano < 1 || strings.TrimSpace(params.AfterID) == "")) {
		return DedupeCandidatePage{}, fmt.Errorf("%w: library, status, cursor, or limit is invalid", ErrInvalidDedupeCandidate)
	}
	query := `SELECT id, library_id, left_scene_id, right_scene_id, suggested_relationship, score,
		evidence_revision, review_status, classification, reviewed_revision, updated_unix_nano, created_at, updated_at
		FROM dedupe_candidates WHERE library_id = ?
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=left_scene_id)
		AND NOT EXISTS (SELECT 1 FROM scene_identity_merges m WHERE m.source_scene_id=right_scene_id)`
	arguments := []any{params.LibraryID}
	if params.Status != "" {
		query += ` AND review_status = ?`
		arguments = append(arguments, params.Status)
	}
	if params.HasCursor {
		query += ` AND (updated_unix_nano < ? OR (updated_unix_nano = ? AND id < ?))`
		arguments = append(arguments, params.AfterUpdatedUnixNano, params.AfterUpdatedUnixNano, params.AfterID)
	}
	query += ` ORDER BY updated_unix_nano DESC, id DESC LIMIT ?`
	arguments = append(arguments, params.Limit+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return DedupeCandidatePage{}, fmt.Errorf("list dedupe candidates: %w", err)
	}
	defer rows.Close()
	result, ids := make([]DedupeCandidate, 0), make([]string, 0)
	for rows.Next() {
		candidate, err := scanDedupeCandidate(rows)
		if err != nil {
			return DedupeCandidatePage{}, fmt.Errorf("scan dedupe candidate: %w", err)
		}
		result, ids = append(result, candidate), append(ids, candidate.ID)
	}
	if err := rows.Err(); err != nil {
		return DedupeCandidatePage{}, fmt.Errorf("iterate dedupe candidates: %w", err)
	}
	hasMore := len(result) > params.Limit
	if hasMore {
		result, ids = result[:params.Limit], ids[:params.Limit]
	}
	evidence, err := listDedupeEvidence(ctx, database, database.sql, ids)
	if err != nil {
		return DedupeCandidatePage{}, err
	}
	for index := range result {
		result[index].Evidence = evidence[result[index].ID]
	}
	return DedupeCandidatePage{Items: result, HasMore: hasMore}, nil
}

func (database *Database) ReviewDedupeCandidate(ctx context.Context, id string, params ReviewDedupeCandidateParams) (DedupeCandidate, DedupeDecisionEvent, error) {
	params.Actor, params.Reason = strings.TrimSpace(params.Actor), strings.TrimSpace(params.Reason)
	if !validDedupeDecision(params.Decision) || params.Actor == "" || len(params.Actor) > 191 ||
		params.EvidenceRevision < 1 || params.ExpectedReviewedRevision < 0 ||
		len(params.Reason) > 500 || (params.Decision == DedupeDecisionClassify && !validDedupeRelationship(params.Classification)) ||
		(params.Classification != "" && !validDedupeRelationship(params.Classification)) {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("%w: decision, actor, reason, or classification is invalid", ErrInvalidDedupeDecision)
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("begin dedupe review: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	candidate, err := scanDedupeCandidate(transaction.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		left_scene_id, right_scene_id, suggested_relationship, score, evidence_revision, review_status,
		classification, reviewed_revision, updated_unix_nano, created_at, updated_at FROM dedupe_candidates WHERE id = ?`), strings.TrimSpace(id)))
	if errors.Is(err, sql.ErrNoRows) {
		return DedupeCandidate{}, DedupeDecisionEvent{}, ErrDedupeCandidateNotFound
	}
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("get dedupe candidate for review: %w", err)
	}
	if candidate.EvidenceRevision != params.EvidenceRevision || candidate.ReviewedRevision != params.ExpectedReviewedRevision {
		return DedupeCandidate{}, DedupeDecisionEvent{}, ErrDedupeReviewConflict
	}
	previousUpdatedUnixNano := candidate.UpdatedUnixNano
	classification := params.Classification
	switch params.Decision {
	case DedupeDecisionAccept:
		candidate.ReviewStatus = DedupeReviewAccepted
		if classification == "" {
			classification = candidate.SuggestedRelationship
		}
	case DedupeDecisionReject:
		candidate.ReviewStatus, classification = DedupeReviewRejected, DedupeRelationshipUnrelated
	case DedupeDecisionKeepSeparate:
		candidate.ReviewStatus = DedupeReviewKeepSeparate
		if classification == "" {
			classification = DedupeRelationshipUnrelated
		}
	case DedupeDecisionDefer:
		candidate.ReviewStatus = DedupeReviewDeferred
		classification = candidate.Classification
	case DedupeDecisionClassify:
		candidate.ReviewStatus = DedupeReviewClassified
	}
	candidate.Classification, candidate.ReviewedRevision = classification, candidate.EvidenceRevision
	candidate.UpdatedAt = time.Now().UTC()
	candidate.UpdatedUnixNano = candidate.UpdatedAt.UnixNano()
	eventID, err := newUUIDv7()
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("create dedupe decision identifier: %w", err)
	}
	event := DedupeDecisionEvent{ID: eventID, CandidateID: candidate.ID, LibraryID: candidate.LibraryID,
		LeftSceneID: candidate.LeftSceneID, RightSceneID: candidate.RightSceneID, Decision: params.Decision,
		Classification: classification, Actor: params.Actor, Reason: params.Reason,
		EvidenceRevision: candidate.EvidenceRevision, CreatedAt: candidate.UpdatedAt}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO dedupe_decision_events
		(id, candidate_id, library_id, left_scene_id, right_scene_id, decision, classification, actor,
		reason, evidence_revision, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), event.ID,
		event.CandidateID, event.LibraryID, event.LeftSceneID, event.RightSceneID, event.Decision,
		event.Classification, event.Actor, event.Reason, event.EvidenceRevision, formatTime(event.CreatedAt)); err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("append dedupe decision: %w", err)
	}
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE dedupe_candidates SET review_status = ?,
		classification = ?, reviewed_revision = ?, updated_unix_nano = ?, updated_at = ? WHERE id = ? AND evidence_revision = ?
		AND reviewed_revision = ? AND updated_unix_nano = ?`), candidate.ReviewStatus, candidate.Classification,
		candidate.ReviewedRevision, candidate.UpdatedUnixNano, formatTime(candidate.UpdatedAt), candidate.ID,
		params.EvidenceRevision, params.ExpectedReviewedRevision, previousUpdatedUnixNano)
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("apply dedupe decision: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("read dedupe review update count: %w", err)
	}
	if affected != 1 {
		return DedupeCandidate{}, DedupeDecisionEvent{}, ErrDedupeReviewConflict
	}
	evidence, err := listDedupeEvidence(ctx, database, transaction, []string{candidate.ID})
	if err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, err
	}
	candidate.Evidence = evidence[candidate.ID]
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.dedupe", json.RawMessage(`{"operation":"decision_recorded"}`)); err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, err
	}
	if err := transaction.Commit(); err != nil {
		return DedupeCandidate{}, DedupeDecisionEvent{}, fmt.Errorf("commit dedupe review: %w", err)
	}
	return candidate, event, nil
}

func (database *Database) ListDedupeDecisionEvents(ctx context.Context, candidateID string, limit int) ([]DedupeDecisionEvent, error) {
	if strings.TrimSpace(candidateID) == "" || limit < 1 || limit > 200 {
		return nil, fmt.Errorf("%w: candidate and limit from 1 to 200 are required", ErrInvalidDedupeDecision)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, candidate_id, library_id,
		left_scene_id, right_scene_id, decision, classification, actor, reason, evidence_revision, created_at
		FROM dedupe_decision_events WHERE candidate_id = ? ORDER BY created_at DESC, id DESC LIMIT ?`),
		strings.TrimSpace(candidateID), limit)
	if err != nil {
		return nil, fmt.Errorf("list dedupe decision events: %w", err)
	}
	defer rows.Close()
	result := make([]DedupeDecisionEvent, 0)
	for rows.Next() {
		var event DedupeDecisionEvent
		var createdAt string
		if err := rows.Scan(&event.ID, &event.CandidateID, &event.LibraryID, &event.LeftSceneID,
			&event.RightSceneID, &event.Decision, &event.Classification, &event.Actor, &event.Reason,
			&event.EvidenceRevision, &createdAt); err != nil {
			return nil, fmt.Errorf("scan dedupe decision event: %w", err)
		}
		event.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dedupe decision events: %w", err)
	}
	return result, nil
}

type dedupeRows interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}

type dedupeScanner interface{ Scan(...any) error }

func getDedupeCandidateTx(ctx context.Context, database *Database, transaction *sql.Tx, libraryID, leftID, rightID string) (DedupeCandidate, bool, error) {
	candidate, err := scanDedupeCandidate(transaction.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		left_scene_id, right_scene_id, suggested_relationship, score, evidence_revision, review_status,
		classification, reviewed_revision, updated_unix_nano, created_at, updated_at FROM dedupe_candidates
		WHERE library_id = ? AND left_scene_id = ? AND right_scene_id = ?`), libraryID, leftID, rightID))
	if errors.Is(err, sql.ErrNoRows) {
		return DedupeCandidate{}, false, nil
	}
	if err != nil {
		return DedupeCandidate{}, false, fmt.Errorf("find dedupe candidate: %w", err)
	}
	return candidate, true, nil
}

func scanDedupeCandidate(row dedupeScanner) (DedupeCandidate, error) {
	var candidate DedupeCandidate
	var createdAt, updatedAt string
	if err := row.Scan(&candidate.ID, &candidate.LibraryID, &candidate.LeftSceneID, &candidate.RightSceneID,
		&candidate.SuggestedRelationship, &candidate.Score, &candidate.EvidenceRevision, &candidate.ReviewStatus,
		&candidate.Classification, &candidate.ReviewedRevision, &candidate.UpdatedUnixNano, &createdAt, &updatedAt); err != nil {
		return DedupeCandidate{}, err
	}
	var err error
	candidate.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return DedupeCandidate{}, err
	}
	candidate.UpdatedAt, err = parseTime(updatedAt)
	return candidate, err
}

func listDedupeEvidence(ctx context.Context, database *Database, rowsSource dedupeRows, candidateIDs []string) (map[string][]DedupeEvidence, error) {
	result := make(map[string][]DedupeEvidence, len(candidateIDs))
	if len(candidateIDs) == 0 {
		return result, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(candidateIDs)), ",")
	arguments := make([]any, len(candidateIDs))
	for index, id := range candidateIDs {
		arguments[index] = id
	}
	rows, err := rowsSource.QueryContext(ctx, database.bind(`SELECT id, candidate_id, kind, algorithm,
		algorithm_version, score, observations_json, observed_at, created_at FROM dedupe_evidence
		WHERE candidate_id IN (`+placeholders+`) ORDER BY created_at, id`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list dedupe evidence: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var evidence DedupeEvidence
		var observations, observedAt, createdAt string
		if err := rows.Scan(&evidence.ID, &evidence.CandidateID, &evidence.Kind, &evidence.Algorithm,
			&evidence.AlgorithmVersion, &evidence.Score, &observations, &observedAt, &createdAt); err != nil {
			return nil, fmt.Errorf("scan dedupe evidence: %w", err)
		}
		evidence.ObservationsJSON = json.RawMessage(observations)
		evidence.ObservedAt, err = parseTime(observedAt)
		if err != nil {
			return nil, err
		}
		evidence.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		result[evidence.CandidateID] = append(result[evidence.CandidateID], evidence)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate dedupe evidence: %w", err)
	}
	return result, nil
}

func validateDedupeCandidate(params UpsertDedupeCandidateParams) ([]DedupeEvidenceInput, []string, error) {
	if params.LibraryID == "" || params.LeftSceneID == "" || params.RightSceneID == "" ||
		params.LeftSceneID == params.RightSceneID || !validDedupeRelationship(params.SuggestedRelationship) ||
		params.SuggestedRelationship == DedupeRelationshipUnrelated || !finiteUnitScore(params.Score) ||
		len(params.Evidence) == 0 || len(params.Evidence) > 50 {
		return nil, nil, fmt.Errorf("%w: scene pair, relationship, score, and 1 to 50 evidence observations are required", ErrInvalidDedupeCandidate)
	}
	inputs, keys, seen := make([]DedupeEvidenceInput, len(params.Evidence)), make([]string, len(params.Evidence)), map[string]struct{}{}
	for index, input := range params.Evidence {
		input.Algorithm, input.AlgorithmVersion = strings.TrimSpace(input.Algorithm), strings.TrimSpace(input.AlgorithmVersion)
		if !validDedupeEvidenceKind(input.Kind) || input.Algorithm == "" || len(input.Algorithm) > 120 ||
			input.AlgorithmVersion == "" || len(input.AlgorithmVersion) > 80 || !finiteUnitScore(input.Score) ||
			input.ObservedAt.IsZero() || !json.Valid(input.ObservationsJSON) || len(input.ObservationsJSON) > 4<<10 {
			return nil, nil, fmt.Errorf("%w: evidence is invalid or outside configured bounds", ErrInvalidDedupeCandidate)
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, input.ObservationsJSON); err != nil {
			return nil, nil, fmt.Errorf("%w: compact evidence observations", ErrInvalidDedupeCandidate)
		}
		input.ObservationsJSON = json.RawMessage(compact.Bytes())
		digest := sha256.Sum256([]byte(strings.Join([]string{string(input.Kind), input.Algorithm,
			input.AlgorithmVersion, strconv.FormatFloat(input.Score, 'g', -1, 64), compact.String()}, "\x00")))
		keys[index] = hex.EncodeToString(digest[:])
		if _, duplicate := seen[keys[index]]; duplicate {
			return nil, nil, fmt.Errorf("%w: duplicate evidence observation", ErrInvalidDedupeCandidate)
		}
		seen[keys[index]] = struct{}{}
		inputs[index] = input
	}
	sort.SliceStable(inputs, func(left, right int) bool { return keys[left] < keys[right] })
	// Keep keys aligned after deterministic input ordering.
	for index, input := range inputs {
		digest := sha256.Sum256([]byte(strings.Join([]string{string(input.Kind), input.Algorithm,
			input.AlgorithmVersion, strconv.FormatFloat(input.Score, 'g', -1, 64), string(input.ObservationsJSON)}, "\x00")))
		keys[index] = hex.EncodeToString(digest[:])
	}
	return inputs, keys, nil
}

func validDedupeRelationship(value DedupeRelationship) bool {
	switch value {
	case DedupeRelationshipExactBytes, DedupeRelationshipLikelyRemux, DedupeRelationshipAlternateEncode,
		DedupeRelationshipLogicalScene, DedupeRelationshipEdition, DedupeRelationshipPartialOverlap,
		DedupeRelationshipUnrelated:
		return true
	default:
		return false
	}
}

func validDedupeEvidenceKind(value DedupeEvidenceKind) bool {
	switch value {
	case DedupeEvidenceExactBytes, DedupeEvidenceStreamIdentity, DedupeEvidencePerceptualVideo,
		DedupeEvidenceAudioFingerprint, DedupeEvidenceTimelineAlignment, DedupeEvidenceProviderIdentity,
		DedupeEvidenceNormalizedMetadata, DedupeEvidenceTechnicalMetadata, DedupeEvidenceSegmentOverlap:
		return true
	default:
		return false
	}
}

func validDedupeReviewStatus(value DedupeReviewStatus) bool {
	switch value {
	case DedupeReviewPending, DedupeReviewAccepted, DedupeReviewRejected, DedupeReviewKeepSeparate,
		DedupeReviewDeferred, DedupeReviewClassified:
		return true
	default:
		return false
	}
}

func validDedupeDecision(value DedupeDecision) bool {
	switch value {
	case DedupeDecisionAccept, DedupeDecisionReject, DedupeDecisionKeepSeparate,
		DedupeDecisionDefer, DedupeDecisionClassify:
		return true
	default:
		return false
	}
}

func finiteUnitScore(value float64) bool {
	return !math.IsNaN(value) && !math.IsInf(value, 0) && value >= 0 && value <= 1
}
