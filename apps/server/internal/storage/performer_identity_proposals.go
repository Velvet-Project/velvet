package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

// The "possible same performer" list.
// It is the library's performer_identity Match Review items, the one place everything that
// suggests two performers are one person without StashDB's word goes: pairs a corroboration or a
// bare name proposed, pairs that hold two StashDB people (never merged until StashDB joins them),
// records the split left whole because the evidence tied, and the scene apply's same-name ties
// (decided on their scene).

// Possible-same-performer kinds.
const (
	PerformerProposalPair  = "pair"
	PerformerProposalSplit = "split"
	PerformerProposalTie   = "tie"
)

// Possible-same-performer reasons, for the list's filter.
const (
	PerformerProposalReasonStashDB      = "stashdb_people_differ"
	PerformerProposalReasonContradicted = "contradicted"
	PerformerProposalReasonNameOnly     = "name_only"
	PerformerProposalReasonCorroborated = "corroborated"
	PerformerProposalReasonSplit        = "ambiguous_split"
	PerformerProposalReasonTie          = "scene_tie"
	PerformerProposalReasonRehome       = performerRehomeRule
)

// Performer proposals store evidence in a fixed object with string arrays. Match
// those fields in the text so unreadable legacy evidence cannot abort a page or
// index build. This expression is shared with the partial index definition.
const performerProposalPrioritySQL = `CASE
    WHEN ((match_kind)::text = 'performer_tie'::text) THEN 1
    WHEN (evidence_json ~ '"rule"\s*:\s*"ambiguous_split/1"'::text) THEN 2
    WHEN (evidence_json ~ '"stashdbPeople"\s*:\s*\[\s*"'::text) THEN 4
    WHEN (evidence_json ~ '"rule"\s*:\s*"provider_id_rehome"'::text) THEN 7
    WHEN (evidence_json ~ '"contradictions"\s*:\s*\[\s*"'::text) THEN 3
    WHEN (evidence_json !~ '"corroborations"\s*:\s*\[\s*"'::text) THEN 5
    ELSE 6
END`

const performerProposalKindsSQL = `match_kind::text IN ('performer_identity','performer_tie')`

var performerProposalReasons = [...]string{
	"",
	PerformerProposalReasonTie,
	PerformerProposalReasonSplit,
	PerformerProposalReasonContradicted,
	PerformerProposalReasonStashDB,
	PerformerProposalReasonNameOnly,
	PerformerProposalReasonCorroborated,
	PerformerProposalReasonRehome,
}

// PerformerIdentityProposal is one item of the list.
type PerformerIdentityProposal struct {
	ID, ProviderID, Kind, Reason, Status string
	// SceneID is the scene a tie was found on.
	SceneID                                  string
	NameKeys, Corroborations, Contradictions []string
	// StashDBPeople lists the distinct StashDB people the proposal has to account for.
	StashDBPeople []string
	// Mergeable is a pair whose merge the current evidence allows.
	Mergeable       bool
	Performers      []PerformerProposalSide
	ObservedAt      time.Time
	ProviderIDMoves []PerformerProposalProviderIDMove
	// StaysFingerprint, on a pending provider ID move card whose every ID stays, is the
	// fingerprint of the evidence it shows, which "Seen" sends back; empty otherwise.
	StaysFingerprint string
	// Scenes are the scenes the item is about, with whom each provider credits on them.
	Scenes []PerformerProposalScene
}

// PerformerProposalProviderIDMove identifies a provider ID under review and its scene support.
type PerformerProposalProviderIDMove struct {
	Namespace           string `json:"namespace"`
	ExternalID          string `json:"externalId"`
	SourceID            string `json:"sourceId"`
	DestinationID       string `json:"destinationId"`
	AgreeingScenes      int    `json:"agreeingScenes"`
	DisagreeingScenes   int    `json:"disagreeingScenes"`
	ContradictingScenes int    `json:"contradictingScenes"`
	UnconfirmedScenes   int    `json:"unconfirmedScenes"`
	// PreviouslyUndone is a move an administrator applied and undid: it waits for Move ID or "not
	// the same" and is never applied automatically.
	PreviouslyUndone bool `json:"previouslyUndone,omitempty"`
	// ProfileVerdict is what the ID's own profile decided (supported, blocked or stays; empty when
	// nothing compared), and ProfileEvidence the fields compared.
	ProfileVerdict  string                           `json:"profileVerdict,omitempty"`
	ProfileEvidence []PerformerRehomeProfileEvidence `json:"profileEvidence,omitempty"`
}

// PerformerProposalSide is one performer of a proposal, with what an administrator compares.
type PerformerProposalSide struct {
	Entity                             CatalogEntity
	Missing                            bool
	Aliases                            []string
	Country, BirthDate, Disambiguation string
	ProviderIDs                        []CatalogEntityAlias
	// Profile is the record's resolved profile, and ProviderProfiles the profile each provider gives
	// each ID the record holds.
	Profile          PerformerProposalProfile
	ProviderProfiles []PerformerProposalProviderProfile
}

// PerformerProposalParams selects a page of the list.
type PerformerProposalParams struct {
	LibraryID string
	// Status is pending (the default), keep_separate, or matched by the scene rule.
	Status, Reason, Cursor string
	// Reasons lists the reasons to include (an administrator includes or
	// excludes each one); none, with no Reason, includes every reason.
	Reasons []string
	Limit   int
}

// PerformerProposalPage is one page, with the total matching the filter.
type PerformerProposalPage struct {
	Items      []PerformerIdentityProposal
	Total      int64
	NextCursor string
}

// ErrPerformerProposalInvalid is a list request outside the bounds.
var ErrPerformerProposalInvalid = errors.New("performer proposal request is invalid")

func performerProposalFilter(params PerformerProposalParams) (string, []any, error) {
	status := params.Status
	if status == "" {
		status = MetadataMatchPending
	}
	if status != MetadataMatchPending && status != MetadataMatchKeepSeparate && status != MetadataMatchMatched {
		return "", nil, ErrPerformerProposalInvalid
	}
	// A pair or split item lists only while its performers exist (a merge left items
	// naming a deleted performer; every merge now moves them to its survivor, and this keeps any
	// other out of the list and its count).
	// Keep the proposal kinds literal so a generic prepared plan can use the partial list index.
	where := ` WHERE library_id = ? AND review_status = ? AND ` + performerProposalKindsSQL
	if status == MetadataMatchKeepSeparate || status == MetadataMatchMatched {
		where += ` AND match_kind = '` + MetadataMatchKindPerformerIdentity + `'`
	}
	if status == MetadataMatchMatched {
		where += ` AND velvet_try_jsonb(evidence_json) ->> 'resolution' = '` + performerSceneRuleResolution + `'`
	}
	// Keep these primary-key probes correlated. A hashed EXISTS subplan reads every entity
	// before the page can return even one proposal.
	where += ` AND (match_kind <> '` + MetadataMatchKindPerformerIdentity + `' OR (EXISTS (SELECT 1 FROM catalog_entities held WHERE held.id = metadata_provider_match_candidates.entity_id OFFSET 0)
			AND (external_id NOT LIKE ? OR EXISTS (SELECT 1 FROM catalog_entities other
				WHERE other.id = substring(metadata_provider_match_candidates.external_id from ` +
		strconv.Itoa(len(MetadataMatchKindPerformerIdentity)+2) + `) OFFSET 0))))`
	args := []any{params.LibraryID, status, MetadataMatchKindPerformerIdentity + ":%"}
	reasons := slices.Clone(params.Reasons)
	if params.Reason != "" {
		reasons = append(reasons, params.Reason)
	}
	if len(reasons) == 0 {
		return where, args, nil
	}
	for _, reason := range reasons {
		priority := slices.Index(performerProposalReasons[:], reason)
		if priority < 1 {
			return "", nil, ErrPerformerProposalInvalid
		}
		args = append(args, priority)
	}
	return where + " AND (" + performerProposalPrioritySQL + ") IN (" + placeholderList(len(reasons)) + ")", args, nil
}

// withoutSeenStaysCards leaves the stays cards marked seen out of a pending list and its count
// (performer_rehome_seen.go); with none, the filter is unchanged, so its plan is too.
func withoutSeenStaysCards(where string, args []any, seen []string) (string, []any) {
	if len(seen) == 0 {
		return where, args
	}
	return where + ` AND NOT (id = ANY(CAST(? AS text[])))`, append(slices.Clone(args), seen)
}

// The UUIDv7 ID fixes a proposal's age even when its evidence is refreshed.
func parsePerformerProposalCursor(cursor string) (int, string, error) {
	if cursor == "" {
		return 0, "", nil
	}
	rank, id, found := strings.Cut(cursor, ":")
	priority, err := strconv.Atoi(rank)
	if !found || err != nil || len(rank) != 1 || priority < 1 || priority >= len(performerProposalReasons) ||
		id == "" || len(id) > 36 {
		return 0, "", ErrPerformerProposalInvalid
	}
	return priority, id, nil
}

// CountPerformerIdentityProposals counts the library's pending list.
func (database *Database) CountPerformerIdentityProposals(ctx context.Context, libraryID string) (int64, error) {
	where, args, err := performerProposalFilter(PerformerProposalParams{LibraryID: libraryID})
	if err != nil {
		return 0, err
	}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return 0, fmt.Errorf("begin performer proposal count: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	seen, err := database.seenPerformerStaysCardsTx(ctx, tx, libraryID)
	if err != nil {
		return 0, err
	}
	where, args = withoutSeenStaysCards(where, args, seen)
	var count int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_provider_match_candidates`+where),
		args...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count performer proposals: %w", err)
	}
	return count, nil
}

func performerProposalPageQuery(where string, args []any, cursorPriority int, cursorID string, limit int) (string, []any) {
	query, pageArgs := `SELECT `+metadataMatchColumns+`, (`+performerProposalPrioritySQL+
		`) AS priority FROM metadata_provider_match_candidates`+where, append([]any(nil), args...)
	if cursorID != "" {
		query += ` AND ((` + performerProposalPrioritySQL + `), id) > (?, ?)`
		pageArgs = append(pageArgs, cursorPriority, cursorID)
	}
	query += ` ORDER BY priority, id LIMIT ?`
	pageArgs = append(pageArgs, limit+1)
	return query, pageArgs
}

// ListPerformerIdentityProposals reads the highest-priority proposals first.
func (database *Database) ListPerformerIdentityProposals(ctx context.Context, params PerformerProposalParams) (PerformerProposalPage, error) {
	cursorPriority, cursorID, err := parsePerformerProposalCursor(params.Cursor)
	if err != nil || params.Limit < 1 || params.Limit > 50 {
		return PerformerProposalPage{}, ErrPerformerProposalInvalid
	}
	if strings.TrimSpace(params.LibraryID) == "" {
		return PerformerProposalPage{}, ErrLibraryNotFound
	}
	// Every read of the page, from its count to the last scene, sees one snapshot on one connection
	// (review: the profiles were read on other connections than the scenes).
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{ReadOnly: true, Isolation: sql.LevelRepeatableRead})
	if err != nil {
		return PerformerProposalPage{}, fmt.Errorf("begin performer proposal list: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryID string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT id FROM libraries WHERE id = ?`), params.LibraryID).Scan(&libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return PerformerProposalPage{}, ErrLibraryNotFound
	}
	if err != nil {
		return PerformerProposalPage{}, fmt.Errorf("get library: %w", err)
	}
	where, args, err := performerProposalFilter(params)
	if err != nil {
		return PerformerProposalPage{}, err
	}
	if params.Status == "" || params.Status == MetadataMatchPending {
		seen, err := database.seenPerformerStaysCardsTx(ctx, tx, params.LibraryID)
		if err != nil {
			return PerformerProposalPage{}, err
		}
		where, args = withoutSeenStaysCards(where, args, seen)
	}
	page := PerformerProposalPage{Items: []PerformerIdentityProposal{}}
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM metadata_provider_match_candidates`+where),
		args...).Scan(&page.Total); err != nil {
		return PerformerProposalPage{}, fmt.Errorf("count performer proposals: %w", err)
	}
	query, pageArgs := performerProposalPageQuery(where, args, cursorPriority, cursorID, params.Limit)
	rows, err := tx.QueryContext(ctx, database.bind(query), pageArgs...)
	if err != nil {
		return PerformerProposalPage{}, fmt.Errorf("list performer proposals: %w", err)
	}
	type rankedCandidate struct {
		MetadataMatchCandidate
		priority int
	}
	items := make([]rankedCandidate, 0, params.Limit+1)
	for rows.Next() {
		var item rankedCandidate
		if err := scanMetadataMatchCandidate(rows, &item.MetadataMatchCandidate, &item.priority); err != nil {
			_ = rows.Close()
			return PerformerProposalPage{}, err
		}
		items = append(items, item)
	}
	if err := rows.Close(); err != nil {
		return PerformerProposalPage{}, err
	}
	if err := rows.Err(); err != nil {
		return PerformerProposalPage{}, err
	}
	if len(items) > params.Limit {
		items = items[:params.Limit]
		last := items[len(items)-1]
		page.NextCursor = strconv.Itoa(last.priority) + ":" + last.ID
	}
	evidence := make([]performerIdentityEvidence, len(items))
	sideIDs := make(map[string]struct{})
	for index, item := range items {
		_ = json.Unmarshal(item.EvidenceJSON, &evidence[index])
		for _, id := range evidence[index].LocalEntityIDs {
			sideIDs[id] = struct{}{}
		}
	}
	sides, err := database.performerProposalSidesTx(ctx, tx, params.LibraryID, slices.Sorted(maps.Keys(sideIDs)))
	if err != nil {
		return PerformerProposalPage{}, err
	}

	namesakes := performerNamesakeCache{}
	profiles := map[string]performerProfile{}
	for index, item := range items {
		proposal := performerProposalFromItem(item.MetadataMatchCandidate, performerProposalReasons[item.priority], evidence[index], sides)
		if proposal.Kind == PerformerProposalPair && len(proposal.Performers) == 2 {
			firstID, secondID := proposal.Performers[0].Entity.ID, proposal.Performers[1].Entity.ID
			proposal.Mergeable = proposal.Reason != PerformerProposalReasonRehome
			for _, id := range []string{firstID, secondID} {
				if _, checked := namesakes[id]; checked {
					continue
				}
				profile, err := database.performerProfileTx(ctx, tx, id)
				if errors.Is(err, ErrCatalogEntityNotFound) {
					proposal.Mergeable = false
					continue
				}
				if err != nil {
					return PerformerProposalPage{}, err
				}
				profiles[id] = profile
				if _, err := database.performerNamesakesTx(ctx, tx, namesakes, profile); err != nil {
					return PerformerProposalPage{}, err
				}
			}
			// Existing pending proposals predate some provider links. Show current evidence
			// without rewriting the stored reason, verdict, or any merge checks.
			first, second := profiles[firstID], profiles[secondID]
			if tmdbPeopleDiffer(first, second) {
				proposal.Mergeable = false
				if !slices.Contains(proposal.Contradictions, performerIdentityTMDBPeopleDiffer) {
					proposal.Contradictions = append(proposal.Contradictions, performerIdentityTMDBPeopleDiffer)
				}
			}
			if proposal.Status == MetadataMatchPending && proposal.Reason != PerformerProposalReasonRehome &&
				first.entity.LibraryID == params.LibraryID && second.entity.LibraryID == params.LibraryID &&
				(first.linksTMDBPerson(second) || second.linksTMDBPerson(first)) {
				proposal.Corroborations = append(proposal.Corroborations, "stashdb_links_tmdb_person")
			}
			people := ambiguousStashDBPeople(namesakes[firstID], namesakes[secondID])
			if len(people) == 0 && proposal.Status == MetadataMatchPending && proposal.Reason != PerformerProposalReasonRehome {
				// A pending whole-record merge uses the currently credited people and profiles.
				proposal.Contradictions = slices.DeleteFunc(proposal.Contradictions, func(contradiction string) bool {
					return contradiction == performerIdentityAmbiguousStashDB
				})
			}
			if len(people) > 0 {
				proposal.Mergeable, proposal.StashDBPeople = false, people
				if !slices.Contains(proposal.Contradictions, performerIdentityAmbiguousStashDB) {
					proposal.Contradictions = append(proposal.Contradictions, performerIdentityAmbiguousStashDB)
				}
			} else if proposal.Mergeable && proposalNeedsProviderCheck(proposal.Performers) {
				checked := database.checkPerformerProviderIDsTx(ctx, tx, item.LibraryID, []string{firstID, secondID}, nil, nil)
				var conflict *PerformerProviderIDsError
				switch {
				case checked == nil:
				case errors.As(checked, &conflict):
					proposal.Mergeable, proposal.StashDBPeople = false, conflict.IDs
				default:
					return PerformerProposalPage{}, checked
				}
			}
		}
		if err := database.hydratePerformerProposalScenesTx(ctx, tx, params.LibraryID, &proposal, evidence[index]); err != nil {
			return PerformerProposalPage{}, err
		}

		page.Items = append(page.Items, proposal)
	}
	return page, nil
}

// Provider evidence can join held IDs, so run the full check if two distinct StashDB
// IDs are visible or if the display limit may have hidden additional aliases.
func proposalNeedsProviderCheck(sides []PerformerProposalSide) bool {
	var firstID string
	for _, side := range sides {
		if len(side.ProviderIDs) == catalogGraphLimit {
			return true
		}
		for _, alias := range side.ProviderIDs {
			if !IsStashDBNamespace(alias.Namespace) {
				continue
			}
			id := strings.TrimSpace(alias.ExternalID)
			if firstID != "" && firstID != id {
				return true
			}
			firstID = id
		}
	}
	return false
}

func performerProposalFromItem(item MetadataMatchCandidate, reason string, evidence performerIdentityEvidence,
	sides map[string]PerformerProposalSide,
) PerformerIdentityProposal {
	proposal := PerformerIdentityProposal{ID: item.ID, ProviderID: item.ProviderID, Status: item.Status, Reason: reason,
		NameKeys: nonNilStrings(evidence.NameKeys), Corroborations: nonNilStrings(evidence.Corroborations),
		Contradictions: nonNilStrings(evidence.Contradictions), StashDBPeople: nonNilStrings(evidence.StashDBPeople),
		ObservedAt: item.ObservedAt, Performers: []PerformerProposalSide{}}
	if evidence.Resolution == performerSceneRuleResolution {
		proposal.Corroborations = append(proposal.Corroborations, evidence.Resolution)
	}
	switch reason {
	case PerformerProposalReasonTie:
		proposal.Kind, proposal.SceneID = PerformerProposalTie, item.EntityID
	case PerformerProposalReasonSplit:
		proposal.Kind = PerformerProposalSplit
	case PerformerProposalReasonRehome:
		proposal.Kind = PerformerProposalPair
		for _, correction := range evidence.Rehomes {
			if len(correction.Aliases) == 0 {
				continue
			}
			alias := correction.Aliases[0] // performerRehomeShownIDs
			proposal.ProviderIDMoves = append(proposal.ProviderIDMoves, PerformerProposalProviderIDMove{
				Namespace: alias.Namespace, ExternalID: alias.ExternalID, SourceID: correction.SourceID,
				DestinationID: correction.DestinationID, AgreeingScenes: len(correction.Agreeing),
				DisagreeingScenes:   len(correction.Disagreeing) + len(correction.Contradicting),
				ContradictingScenes: len(correction.Contradicting),
				UnconfirmedScenes:   len(correction.Unconfirmed),
				PreviouslyUndone:    correction.Undone,
				ProfileVerdict:      correction.ProfileVerdict,
				ProfileEvidence:     correction.ProfileEvidence,
			})
		}
		proposal.StaysFingerprint = performerStaysFingerprint(item.Status, evidence)
	default:
		proposal.Kind = PerformerProposalPair
	}
	// A deleted performer is never shown (a tie may still name one its scene once offered).
	for _, id := range evidence.LocalEntityIDs {
		if side, ok := sides[id]; ok {
			proposal.Performers = append(proposal.Performers, side)
		}
	}
	return proposal
}

// hydratePerformerProposalSceneCountsTx counts, in tx, each side's scenes of libraryID only (the
// catalog-wide count also counted a linked scene of another library). A side is a
// performer, so only scene links count; group memberships never name one.
func (database *Database) hydratePerformerProposalSceneCountsTx(ctx context.Context, tx *sql.Tx, libraryID string,
	entities []CatalogEntity) error {
	if len(entities) == 0 {
		return nil
	}
	byID := make(map[string]*CatalogEntity, len(entities))
	args := make([]any, 0, len(entities)+1)
	for index := range entities {
		byID[entities[index].ID] = &entities[index]
		args = append(args, entities[index].ID)
	}
	args = append(args, libraryID)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT link.entity_id, COUNT(*)
		FROM scene_entity_relationships link JOIN scenes scene ON scene.id = link.scene_id
		WHERE link.entity_id IN (`+placeholderList(len(entities))+`) AND scene.library_id = ?
		GROUP BY link.entity_id`), args...)
	if err != nil {
		return fmt.Errorf("count performer proposal scenes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var count int64
		if err := rows.Scan(&id, &count); err != nil {
			return fmt.Errorf("scan performer proposal scene count: %w", err)
		}
		if entity := byID[id]; entity != nil {
			entity.SceneCount = count
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate performer proposal scene counts: %w", err)
	}
	return nil
}

// performerProposalSidesTx reads, in tx, the performers of the library named by ids; an ID of
// another library's record names no side.
func (database *Database) performerProposalSidesTx(ctx context.Context, tx *sql.Tx, libraryID string,
	ids []string) (map[string]PerformerProposalSide, error) {
	sides := make(map[string]PerformerProposalSide, len(ids))
	if len(ids) == 0 {
		return sides, nil
	}
	idsSQL := ` IN (` + placeholderList(len(ids)) + `) AND entity.library_id = ?`
	args := make([]any, len(ids), len(ids)+1)
	for index, id := range ids {
		args[index] = id
	}
	args = append(args, libraryID)
	entities, err := database.listCatalogEntitiesQueryWith(ctx, tx, `SELECT id, library_id, kind, name, description,
		parent_id, created_at, updated_at FROM catalog_entities entity WHERE entity.id`+idsSQL, args...)
	if err != nil {
		return nil, err
	}
	if err := database.hydratePerformerProposalSceneCountsTx(ctx, tx, libraryID, entities); err != nil {
		return nil, err
	}
	if err := database.hydrateCatalogEntityArtworkWith(ctx, tx, entities); err != nil {
		return nil, err
	}
	for _, entity := range entities {
		sides[entity.ID] = PerformerProposalSide{Entity: entity, Aliases: []string{}, ProviderIDs: []CatalogEntityAlias{},
			Profile:          PerformerProposalProfile{Links: []string{}, Studios: []string{}},
			ProviderProfiles: []PerformerProposalProviderProfile{}}
	}

	country, fieldArgs := database.resolvedEntityFieldSQL("entity", "country")
	birthDate, birthArgs := database.resolvedEntityFieldSQL("entity", "birth_date")
	disambiguation, disambiguationArgs := database.resolvedEntityFieldSQL("entity", "disambiguation")
	aliases, aliasArgs := database.resolvedEntityFieldSQL("entity", "aliases")
	fieldArgs = append(fieldArgs, birthArgs...)
	fieldArgs = append(fieldArgs, disambiguationArgs...)
	fieldArgs = append(fieldArgs, aliasArgs...)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT entity.id,`+country+`,`+birthDate+`,`+disambiguation+`,`+aliases+
		` FROM catalog_entities entity WHERE entity.id`+idsSQL), append(fieldArgs, args...)...)
	if err != nil {
		return nil, fmt.Errorf("resolve performer proposal fields: %w", err)
	}
	for rows.Next() {
		var id, countryJSON, birthJSON, disambiguationJSON, aliasesJSON string
		if err := rows.Scan(&id, &countryJSON, &birthJSON, &disambiguationJSON, &aliasesJSON); err != nil {
			_ = rows.Close()
			return nil, err
		}
		side, ok := sides[id]
		if !ok {
			continue
		}
		side.Country = proposalFieldText(countryJSON)
		side.BirthDate = proposalFieldText(birthJSON)
		side.Disambiguation = proposalFieldText(disambiguationJSON)
		side.Aliases = nonNilStrings(decodeAKAs(aliasesJSON))
		sides[id] = side
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	rows, err = tx.QueryContext(ctx, database.bind(`SELECT a.namespace, a.external_id, a.entity_id, a.created_at, a.retired_into
		FROM catalog_entities entity CROSS JOIN LATERAL (
			SELECT namespace, external_id, entity_id, created_at, retired_into
			FROM catalog_entity_aliases WHERE entity_id = entity.id ORDER BY namespace, external_id LIMIT ?
		) a WHERE entity.id`+idsSQL+` ORDER BY a.entity_id, a.namespace, a.external_id`), append([]any{catalogGraphLimit}, args...)...)
	if err != nil {
		return nil, fmt.Errorf("list performer proposal aliases: %w", err)
	}
	for rows.Next() {
		var alias CatalogEntityAlias
		var created string
		if err := rows.Scan(&alias.Namespace, &alias.ExternalID, &alias.EntityID, &created, &alias.RetiredInto); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if alias.CreatedAt, err = parseTime(created); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("parse performer proposal alias created time: %w", err)
		}
		if side, ok := sides[alias.EntityID]; ok {
			side.ProviderIDs = append(side.ProviderIDs, alias)
			sides[alias.EntityID] = side
		}
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if err := database.hydratePerformerProposalProfilesTx(ctx, tx, libraryID, sides); err != nil {
		return nil, err
	}
	return sides, nil
}

func proposalFieldText(value string) string {
	var text string
	if json.Unmarshal([]byte(value), &text) != nil {
		return ""
	}
	return strings.TrimSpace(text)
}

func nonNilStrings(values []string) []string {
	if values == nil {
		return []string{}
	}
	return values
}

// ReopenPerformerIdentityProposal undoes a "not the same person" decision on a pair: the item is
// pending again, and the pair may be proposed or merged again. On a provider ID move it
// also clears the undo of each move the card lists, so the normal rules decide those moves again,
// and checks the pair's records.
func (database *Database) ReopenPerformerIdentityProposal(ctx context.Context, libraryID, id string) error {
	var missing bool
	err := database.performerIdentityStep(ctx, nil, func(tx *sql.Tx) error {
		missing = false
		if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
			return err
		}
		now := time.Now().UTC()
		var encoded string
		err := tx.QueryRowContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status = ?,
			reviewed_by = '', reviewed_at = NULL, updated_at = ? WHERE id = ? AND library_id = ? AND match_kind = ? AND review_status = ?
			AND evidence_json NOT LIKE ? RETURNING evidence_json`), MetadataMatchPending, formatTime(now), id, libraryID,
			MetadataMatchKindPerformerIdentity, MetadataMatchKeepSeparate, `%"rule":"`+performerSplitReviewRule+`"%`).Scan(&encoded)
		if errors.Is(err, sql.ErrNoRows) {
			missing = true
			return nil
		}
		if err != nil {
			return fmt.Errorf("reopen performer proposal: %w", err)
		}
		var evidence performerIdentityEvidence
		if json.Unmarshal([]byte(encoded), &evidence) == nil && evidence.Rule == performerRehomeRule {
			return database.reopenUndonePerformerRehomesTx(ctx, tx, libraryID, evidence, now)
		}
		return nil
	})
	if err != nil {
		return err
	}
	if missing {
		return ErrMetadataMatchNotFound
	}
	return nil
}

// reopenUndonePerformerRehomesTx clears the undo of each provider ID move the card lists (its
// source, destination and first alias, as planPerformerRehomeTx reads it), and queues checks of
// the records the moves name.
func (database *Database) reopenUndonePerformerRehomesTx(ctx context.Context, tx *sql.Tx, libraryID string,
	evidence performerIdentityEvidence, now time.Time) error {
	var records []string
	for _, move := range evidence.Rehomes {
		if len(move.Aliases) == 0 {
			continue
		}
		records = append(records, move.SourceID, move.DestinationID)
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE performer_identity_corrections
			SET evidence_json = jsonb_set(evidence_json::jsonb, '{reopenedAt}', to_jsonb(CAST(? AS text)))::text
			WHERE library_id = ? AND source_id = ? AND destination_id = ? AND reversed_at <> ''
			AND (evidence_json::jsonb -> 'aliases') @> CAST(? AS jsonb)
			AND COALESCE(evidence_json::jsonb ->> 'reopenedAt', '') = ''`), formatTime(now), libraryID, move.SourceID,
			move.DestinationID, string(mustMetadataJSON(move.Aliases[:1]))); err != nil {
			return fmt.Errorf("reopen an undone provider ID move: %w", err)
		}
	}
	if len(records) == 0 {
		return nil
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id FROM catalog_entities
		WHERE library_id = ? AND kind = ? AND id = ANY(CAST(? AS text[])) ORDER BY id`), libraryID,
		string(CatalogEntityPerformer), sortedUniqueStrings(records))
	if err != nil {
		return fmt.Errorf("find performers to check again: %w", err)
	}
	var queue []string
	for rows.Next() {
		var record string
		if err := rows.Scan(&record); err != nil {
			_ = rows.Close()
			return err
		}
		queue = append(queue, record)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	return database.queuePerformerIdentityChecksTx(ctx, tx, now, queue...)
}

// Possible-same-performer decisions.
const (
	PerformerProposalMerge   = "merge"
	PerformerProposalMoveID  = "move_id"
	PerformerProposalNotSame = "not_same"
	PerformerProposalReopen  = "reopen"
)

// PerformerProposalProviderID is one provider ID of a Move ID card, as Match Review listed it.
type PerformerProposalProviderID struct {
	Namespace, ExternalID string
}

// PerformerProposalShown is what Match Review showed of a Move ID card when the operator clicked:
// its destination and, when ProviderIDs is not nil, the provider IDs it listed. An empty
// DestinationID was not sent.
type PerformerProposalShown struct {
	DestinationID string
	ProviderIDs   []PerformerProposalProviderID
}

// DecidePerformerIdentityProposal decides one item of the library's list, as Match Review decides
// it: merge (refused when StashDB lists two performers), not the same person (remembered, and for
// a record the split left whole, a split), or reopen a "not the same person". A tie is decided on
// its scene, not here. A provider-ID re-home can be applied with move_id.
func (database *Database) DecidePerformerIdentityProposal(ctx context.Context, libraryID, id, decision, actor string) error {
	return database.DecidePerformerIdentityProposalAsShown(ctx, libraryID, id, decision, actor, nil)
}

// DecidePerformerIdentityProposalAsShown is DecidePerformerIdentityProposal for a move_id that
// names what Match Review showed: a card whose destination or provider IDs differ now is out of
// date (decidePerformerRehomeTx). Shown is only for move_id; nil keeps the decision as it was.
func (database *Database) DecidePerformerIdentityProposalAsShown(ctx context.Context, libraryID, id, decision, actor string,
	shown *PerformerProposalShown) error {
	if shown != nil && decision != PerformerProposalMoveID {
		return ErrMetadataClaimInvalid
	}
	var providerID, kind string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT provider_id, match_kind FROM metadata_provider_match_candidates
		WHERE id = ? AND library_id = ?`), id, libraryID).Scan(&providerID, &kind)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrMetadataMatchNotFound
	}
	if err != nil {
		return fmt.Errorf("find performer proposal: %w", err)
	}
	if kind != MetadataMatchKindPerformerIdentity {
		return ErrMetadataClaimInvalid
	}
	switch decision {
	case PerformerProposalReopen:
		return database.ReopenPerformerIdentityProposal(ctx, libraryID, id)
	case PerformerProposalMerge:
		decision = MetadataMatchMerge
	case PerformerProposalMoveID:
	case PerformerProposalNotSame:
		decision = MetadataMatchKeepSeparate
	default:
		return ErrMetadataClaimInvalid
	}
	_, err = database.DecideMetadataMatchCandidate(ctx, MetadataMatchDecisionParams{ProviderID: providerID, CandidateID: id,
		Decision: decision, Actor: actor, Shown: shown})
	return err
}
