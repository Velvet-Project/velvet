package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

// Claim Resolution decides which stored claim, or which operator override,
// supplies a resolved metadata value. It is one module with an explicit policy
// per claim family, built from shared primitives; there is deliberately no
// universal tie-break or single scalar resolver.
//
// Shared primitives:
//   - providerExpiryPolicy: per-provider claim expiry, evaluated at read time
//     against the module clock. Each claim has one fixed expiry instant, so a
//     claim that has expired stays expired. TMDB is the only provider with a
//     policy, and every family that reads TMDB-sourced claims applies it.
//   - claimResolutionNow: the clock every family resolves expiry against.
//   - Claim status: the public entity claim lists state, per claim, whether
//     resolution may use it, decided by the same predicate and clock.
//
// Families:
//   - Entity claims (relational_metadata_claims + metadata_overrides): active
//     override first, then authority, confidence, observation time and claim
//     id, with provider expiry applied.
//   - Scene-provider claims (scene_provider_metadata_claims): each provider's
//     latest observation, then authority, confidence and provider key. Empty
//     or invalid values never hide another provider's value; URLs are
//     additive. Provider expiry applies after the latest observation is
//     chosen, so an expired latest observation does not bring back an older
//     one.
//   - Scene overrides (scene_metadata_overrides): replace resolved values,
//     even when empty.
//   - Assisted scene claims (scene_metadata_claims): authority, confidence,
//     creation time and id, newest first; never expire. Browse and detail
//     share one fragment.
//   - Scene titles (title claims in scene_provider_metadata_claims): their own
//     ranking, published into the scene on write while it is untouched. Claims
//     with the winner's name match key publish one spelling, chosen by
//     provider priority rather than write order. An expired claim cannot win
//     a new publication; a title already published is scene data and expiry
//     never rewrites it.
//   - Relationship claims (scene_catalog_entity_claims): inserted when an
//     assisted preview is applied; their effect is pinned then, not ranked.
//
// Read-time resolution is bulk per page. Resolution and its SQL fragments stay
// private to storage.

// providerExpiryPolicy expires claims from one provider retainMonths calendar
// months after their Core-stamped observation. A provider matches by its
// adapter kind or by the first-party plugin that replaced that adapter.
//
// Expiry is monotonic: each claim has one fixed expiry instant,
// derived only from its observation and the policy, and it is eligible exactly
// while the clock is before it. expiresAt never falls as the observation time
// rises, so at any instant the eligible claims are those observed at or after
// one cutoff, and that cutoff only rises as time moves forward.
type providerExpiryPolicy struct {
	adapterKind, pluginID string
	retainMonths          int
}

// expiresAt is the instant a claim observed at observed stops being eligible.
// The claim is kept retainMonths calendar months through the end of the second
// it was observed in. When that anniversary day does not exist (31 August has
// none in February), the claim expires as the shorter month ends rather than
// rolling forward into the next one.
func (policy providerExpiryPolicy) expiresAt(observed time.Time) time.Time {
	second := observed.UTC().Truncate(time.Second)
	monthEnd := time.Date(second.Year(), second.Month()+time.Month(policy.retainMonths)+1, 1, 0, 0, 0, 0, time.UTC)
	if anniversary := second.AddDate(0, policy.retainMonths, 0); anniversary.Before(monthEnd) {
		return anniversary.Add(time.Second)
	}
	return monthEnd
}

// cutoff is the earliest observation second still eligible at now: a claim is
// eligible exactly when its observation, truncated to the second, is not
// before the cutoff. It inverts expiresAt; when now's day of the month does
// not exist retainMonths earlier, every observation in that shorter month has
// already expired and the cutoff is the start of the following month.
func (policy providerExpiryPolicy) cutoff(now time.Time) time.Time {
	now = now.UTC().Truncate(time.Second)
	month := time.Date(now.Year(), now.Month()-time.Month(policy.retainMonths), 1, 0, 0, 0, 0, time.UTC)
	if now.Day() > month.AddDate(0, 1, -1).Day() {
		return month.AddDate(0, 1, 0)
	}
	return time.Date(month.Year(), month.Month(), now.Day(), now.Hour(), now.Minute(), now.Second(), 0, time.UTC)
}

// claimObservationSecondLayout formats an expiry cutoff for comparison with
// stored observation text. Observations are stored as RFC3339Nano UTC text
// ("2026-03-10T12:00:00Z", "2026-03-10T12:00:00.5Z"), which orders like time
// except inside one second, where a shorter fraction sorts later. The cutoff
// is therefore a whole second without fraction or zone: every observation in
// that second extends it, so sorts after it, and every earlier observation
// differs within it and sorts before. The comparison decides eligibility per
// observation second, exactly as expiresAt does.
const claimObservationSecondLayout = "2006-01-02T15:04:05"

// tmdbClaimExpiry follows TMDB's caching terms: Core may keep TMDB data for at
// most six months after it observed it.
var tmdbClaimExpiry = providerExpiryPolicy{adapterKind: MetadataProviderAdapterTMDB, pluginID: MetadataTMDBPluginID,
	retainMonths: 6}

// providerExpiryPolicies lists every provider whose claims expire. TMDB is the
// only one; a provider without a policy never expires.
var providerExpiryPolicies = []providerExpiryPolicy{tmdbClaimExpiry}

// unexpiredClaimSQL returns a predicate that is true when the claim row (alias
// claim) joined to its provider row (alias provider) is not expired under any
// policy at now. Observation times are compared as stored text against a
// whole-second cutoff (claimObservationSecondLayout), so the predicate needs
// no per-row arithmetic and keeps using the observation indexes.
func unexpiredClaimSQL(policies []providerExpiryPolicy, provider, claim string, now time.Time) (string, []any) {
	if len(policies) == 0 {
		return "1=1", nil
	}
	conditions := make([]string, 0, len(policies))
	arguments := make([]any, 0, 3*len(policies))
	for _, policy := range policies {
		conditions = append(conditions, fmt.Sprintf("((%[1]s.adapter_kind <> ? AND %[1]s.plugin_id <> ?) OR %[2]s.observed_at >= ?)",
			provider, claim))
		arguments = append(arguments, policy.adapterKind, policy.pluginID,
			policy.cutoff(now).Format(claimObservationSecondLayout))
	}
	return strings.Join(conditions, " AND "), arguments
}

// matchingExpiryPolicies returns the policies that apply to a provider row,
// matched exactly as unexpiredClaimSQL matches them.
func matchingExpiryPolicies(policies []providerExpiryPolicy, adapterKind, pluginID string) []providerExpiryPolicy {
	matching := []providerExpiryPolicy{}
	for _, policy := range policies {
		if adapterKind == policy.adapterKind || pluginID == policy.pluginID {
			matching = append(matching, policy)
		}
	}
	return matching
}

// claimExpiresAt is when the first of policies expires a claim observed at
// observed, the instant resolution first rejects it; ok is false when no
// policy applies.
func claimExpiresAt(policies []providerExpiryPolicy, observed time.Time) (expiresAt time.Time, ok bool) {
	for _, policy := range policies {
		if candidate := policy.expiresAt(observed); !ok || candidate.Before(expiresAt) {
			expiresAt, ok = candidate, true
		}
	}
	return expiresAt, ok
}

// MetadataClaimStatus states whether Claim Resolution may use a listed claim.
type MetadataClaimStatus string

const (
	// MetadataClaimEligible claims are resolution candidates; an override
	// projected as a claim is eligible too.
	MetadataClaimEligible MetadataClaimStatus = "eligible"
	// MetadataClaimExpired claims come from a provider whose expiry policy has
	// expired them. They stay listed with the time they expired.
	MetadataClaimExpired MetadataClaimStatus = "expired"
	// MetadataClaimNoProvider claims name a provider key that no provider in
	// the entity's library has, such as the manual claim an override seeds.
	// They stay listed as evidence but never resolve.
	MetadataClaimNoProvider MetadataClaimStatus = "no_provider"
)

// claimResolutionNow is the clock claim expiry resolves against.
func (database *Database) claimResolutionNow() time.Time {
	if database.claimClock != nil {
		return database.claimClock().UTC()
	}
	return time.Now().UTC()
}

// Entity claim family.

// entityClaimRankOrder ranks entity claims: authority, then confidence, then
// the most recent observation, then the lowest claim id as a stable tie-break.
// The resolver and the public claim list share it.
const entityClaimRankOrder = `c.authority DESC,c.confidence DESC,c.observed_at DESC,c.id ASC`

// entityClaimExpiry is the expiry the entity family applies.
var entityClaimExpiry = providerExpiryPolicies

const entityOverrideReason = "active user override"

// resolveEntityClaim resolves one entity field: an active override wins;
// otherwise the best-ranked eligible provider claim does.
func (database *Database) resolveEntityClaim(ctx context.Context, entityID, field string) (MetadataResolution, error) {
	field = strings.TrimSpace(field)
	if entityID == "" || field == "" || len(field) > 80 {
		return MetadataResolution{}, ErrMetadataResolutionNotFound
	}
	var override MetadataOverride
	var overrideValue, overrideCreated string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT id, entity_id, field_name, value_json,
		actor, created_at FROM metadata_overrides WHERE entity_id = ? AND field_name = ? AND active_key = 'active'`),
		entityID, field).Scan(&override.ID, &override.EntityID, &override.Field, &overrideValue, &override.Actor, &overrideCreated)
	if err == nil {
		override.ValueJSON = json.RawMessage(overrideValue)
		override.CreatedAt, err = parseTime(overrideCreated)
		if err != nil {
			return MetadataResolution{}, fmt.Errorf("parse metadata override created time: %w", err)
		}
		count, err := database.countEligibleEntityClaims(ctx, database.sql, entityID, field)
		if err != nil {
			return MetadataResolution{}, err
		}
		return entityOverrideResolution(override, count), nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return MetadataResolution{}, fmt.Errorf("find active metadata override: %w", err)
	}
	return database.resolveEntityProviderClaim(ctx, entityID, field)
}

// Entity candidate counts follow one rule on every path (resolve, set and clear
// override): CandidateCount is the number of eligible provider claims for the
// field, the claims that could resolve it if no override were active. The
// override itself is never counted, nor are claims that are not eligible
// (expired, or from a provider without a row in the entity's library, such as
// the manual claim an override seeds). ListMetadataClaims still lists every
// stored claim.

// entityClaimRowQuerier is the read surface shared by *sql.DB and *sql.Tx, so
// paths that hold a transaction count candidates inside it.
type entityClaimRowQuerier interface {
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// countEligibleEntityClaims counts a field's eligible provider claims.
func (database *Database) countEligibleEntityClaims(ctx context.Context, querier entityClaimRowQuerier, entityID,
	field string) (int64, error) {
	from, arguments := eligibleEntityClaimsFrom(database.claimResolutionNow(), entityID, field)
	var count int64
	if err := querier.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) `+from), arguments...).Scan(&count); err != nil {
		return 0, fmt.Errorf("count metadata resolution candidates: %w", err)
	}
	return count, nil
}

// entityOverrideResolution explains an override winning a field.
func entityOverrideResolution(override MetadataOverride, candidateCount int64) MetadataResolution {
	return MetadataResolution{EntityID: override.EntityID, Field: override.Field, Source: MetadataResolutionOverride,
		OverrideID: &override.ID, ValueJSON: override.ValueJSON, CandidateCount: candidateCount,
		ObservedAt: override.CreatedAt, Reason: entityOverrideReason}
}

// eligibleEntityClaimsFrom is the FROM/WHERE shared by the entity resolver and
// its candidate count. A claim is eligible when its provider row exists in the
// entity's library and no expiry policy has expired it; claims from providers
// without a row (such as the manual claim an override seeds) never resolve.
func eligibleEntityClaimsFrom(now time.Time, entityID, field string) (string, []any) {
	unexpired, expiryArguments := unexpiredClaimSQL(entityClaimExpiry, "p", "c", now)
	return `FROM relational_metadata_claims c
		JOIN catalog_entities e ON e.id=c.entity_id
		JOIN metadata_providers p ON p.library_id=e.library_id AND p.provider_key=c.provider
		WHERE c.entity_id=? AND c.field_name=? AND ` + unexpired, append([]any{entityID, field}, expiryArguments...)
}

// resolveEntityProviderClaim resolves a field from provider claims alone,
// ignoring any override.
func (database *Database) resolveEntityProviderClaim(ctx context.Context, entityID, field string) (MetadataResolution, error) {
	from, arguments := eligibleEntityClaimsFrom(database.claimResolutionNow(), entityID, field)
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT c.id,c.entity_id,c.field_name,c.value_json,
		c.provider,c.provider_version,c.evidence_json,c.confidence,c.authority,c.observed_at,c.created_at
		`+from+` ORDER BY `+entityClaimRankOrder+` LIMIT 2`), arguments...)
	if err != nil {
		return MetadataResolution{}, fmt.Errorf("list resolvable metadata claims: %w", err)
	}
	claims, err := scanMetadataClaimRows(rows, "resolvable")
	if err != nil {
		return MetadataResolution{}, err
	}
	if len(claims) == 0 {
		return MetadataResolution{}, ErrMetadataResolutionNotFound
	}
	count, err := database.countEligibleEntityClaims(ctx, database.sql, entityID, field)
	if err != nil {
		return MetadataResolution{}, err
	}
	winner := claims[0]
	reason := "only provider claim"
	if len(claims) > 1 {
		reason = explainEntityClaimWinner(winner, claims[1])
	}
	return MetadataResolution{EntityID: entityID, Field: field, Source: MetadataResolutionClaim,
		ProviderKey: winner.Provider, ProviderVersion: winner.ProviderVersion, ClaimID: &winner.ID,
		ValueJSON: winner.ValueJSON, Confidence: winner.Confidence, Authority: winner.Authority,
		CandidateCount: count, ObservedAt: winner.ObservedAt, Reason: reason}, nil
}

// explainEntityClaimWinner names the first ranking step that separated the
// winner from the runner-up.
func explainEntityClaimWinner(winner, runner MetadataClaim) string {
	switch {
	case winner.Authority != runner.Authority:
		return "highest authority"
	case winner.Confidence != runner.Confidence:
		return "highest confidence among equal-authority claims"
	case !winner.ObservedAt.Equal(runner.ObservedAt):
		return "most recently observed among equal-ranked claims"
	default:
		return "stable identifier tie-break among equal-ranked claims"
	}
}

// rankedEntityClaims lists every stored claim for a field in rank order,
// expired and provider-less claims included: the public claim list keeps claims
// independently from the resolved value, and states each one's status.
func (database *Database) rankedEntityClaims(ctx context.Context, entityID, field string, limit int) ([]MetadataClaim, error) {
	return database.listEntityClaims(ctx, database.sql, "ranked", `c.entity_id = ? AND c.field_name = ?`, []any{entityID, field},
		entityClaimRankOrder, limit)
}

// listEntityClaims lists stored entity claims matching where (over claim alias
// c) in the given order, each with its status. The status is decided in the
// same statement by the predicate eligibleEntityClaimsFrom resolves with, at
// the same clock: a claim is eligible exactly when it would be a resolution
// candidate. An expired claim also reports when it expired: the fixed instant
// its provider's policy derives from its observation.
func (database *Database) listEntityClaims(ctx context.Context, runner queryContextRunner, label, where string, whereArguments []any, order string,
	limit int) ([]MetadataClaim, error) {
	now := database.claimResolutionNow()
	unexpired, expiryArguments := unexpiredClaimSQL(entityClaimExpiry, "p", "c", now)
	arguments := append(append(append([]any{}, expiryArguments...), whereArguments...), limit)
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT c.id, c.entity_id, c.field_name, c.value_json,
		c.provider, c.provider_version, c.evidence_json, c.confidence, c.authority, c.observed_at, c.created_at,
		CASE WHEN p.id IS NULL THEN 'no_provider' WHEN `+unexpired+` THEN 'eligible' ELSE 'expired' END,
		COALESCE(p.adapter_kind, ''), COALESCE(p.plugin_id, '')
		FROM relational_metadata_claims c
		LEFT JOIN catalog_entities e ON e.id = c.entity_id
		LEFT JOIN metadata_providers p ON p.library_id = e.library_id AND p.provider_key = c.provider
		WHERE `+where+` ORDER BY `+order+` LIMIT ?`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list %s metadata claims: %w", label, err)
	}
	defer rows.Close()
	claims := []MetadataClaim{}
	for rows.Next() {
		var status, adapterKind, pluginID string
		claim, err := scanMetadataClaim(rows, &status, &adapterKind, &pluginID)
		if err != nil {
			return nil, err
		}
		claim.Status = MetadataClaimStatus(status)
		if claim.Status == MetadataClaimExpired {
			if expired, ok := claimExpiresAt(matchingExpiryPolicies(entityClaimExpiry, adapterKind, pluginID),
				claim.ObservedAt); ok {
				claim.ExpiredAt = &expired
			}
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s metadata claims: %w", label, err)
	}
	return claims, nil
}

func scanMetadataClaimRows(rows *sql.Rows, label string) ([]MetadataClaim, error) {
	defer rows.Close()
	claims := []MetadataClaim{}
	for rows.Next() {
		claim, err := scanMetadataClaim(rows)
		if err != nil {
			return nil, err
		}
		claims = append(claims, claim)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate %s metadata claims: %w", label, err)
	}
	return claims, nil
}

// projectActiveEntityOverrides is the entity graph's effective-value view: each
// field with an active override shows only that override, as a manual claim,
// ahead of the remaining provider claims in their given order. The projected
// override is what resolves, so it is eligible and never expires. Raw competing
// claims stay available through ListMetadataClaims with their provenance.
func (database *Database) projectActiveEntityOverrides(ctx context.Context, runner queryContextRunner, entityID string, claims []MetadataClaim,
	limit int) ([]MetadataClaim, error) {
	rows, err := runner.QueryContext(ctx, database.bind(`SELECT field_name, value_json, created_at
		FROM metadata_overrides WHERE entity_id=? AND active_key='active' ORDER BY field_name`), entityID)
	if err != nil {
		return nil, fmt.Errorf("list active metadata overrides: %w", err)
	}
	defer rows.Close()
	overriddenFields := map[string]bool{}
	effective := []MetadataClaim{}
	for rows.Next() {
		var field, value, created string
		if err := rows.Scan(&field, &value, &created); err != nil {
			return nil, fmt.Errorf("scan active metadata override: %w", err)
		}
		observed, err := parseTime(created)
		if err != nil {
			return nil, err
		}
		overriddenFields[field] = true
		effective = append(effective, MetadataClaim{EntityID: entityID, Field: field, ValueJSON: json.RawMessage(value),
			Provider: "manual", ProviderVersion: "manual-v1", EvidenceJSON: json.RawMessage(`{"origin":"operator"}`),
			Confidence: 1, Authority: 100, ObservedAt: observed, CreatedAt: observed, Status: MetadataClaimEligible})
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate active metadata overrides: %w", err)
	}
	for _, claim := range claims {
		if !overriddenFields[claim.Field] {
			effective = append(effective, claim)
		}
	}
	if len(effective) > limit {
		effective = effective[:limit]
	}
	return effective, nil
}

// Scene-provider claim family.

// sceneProviderClaimExpiry is the expiry the scene-provider family applies:
// TMDB-sourced scene claims expire like every TMDB-sourced claim.
var sceneProviderClaimExpiry = providerExpiryPolicies

// sceneProviderClaimRankOrder ranks each provider's latest observation of a
// field: authority, then confidence, then provider key. Within one provider
// and rank, "description" is read before "details", which supply the same
// value. When refreshes completed is deliberately not a priority.
const sceneProviderClaimRankOrder = `c.authority DESC,c.confidence DESC,p.provider_key,c.field_name,c.id`

// latestSceneProviderObservationSQL keeps only each provider's latest
// observation of a field (claim alias c): a provider's newer observation, even
// an empty one, replaces its older ones. Observation times compare as time
// (observedOrderSQL). Description and details are the exception: see
// latestNonEmptySceneDescriptionSQL.
var latestSceneProviderObservationSQL = `NOT EXISTS (SELECT 1 FROM scene_provider_metadata_claims newer
			WHERE newer.scene_id=c.scene_id AND newer.provider_id=c.provider_id AND newer.field_name=c.field_name
			AND (` + observedOrderSQL("newer.observed_at") + `>` + observedOrderSQL("c.observed_at") + ` OR (` +
	observedOrderSQL("newer.observed_at") + `=` + observedOrderSQL("c.observed_at") + ` AND newer.id>c.id)))`

// latestNonEmptySceneDescriptionSQL keeps a provider's latest description that
// still has text. A later empty observation, such as a provider clearing
// details, does not erase the older text. A later observation that adds or
// changes the text replaces it. Stash observations stay stored as their own
// rows, so an older Stash description remains available when the newest one
// is empty.
var latestNonEmptySceneDescriptionSQL = `NOT EXISTS (SELECT 1 FROM scene_provider_metadata_claims newer
			WHERE newer.scene_id=c.scene_id AND newer.provider_id=c.provider_id AND newer.field_name=c.field_name
			AND jsonb_typeof(velvet_try_jsonb(newer.value_json))='string'
			AND regexp_replace(velvet_try_jsonb(newer.value_json) #>> '{}', '^\s+|\s+$', '', 'g')<>''
			AND (` + observedOrderSQL("newer.observed_at") + `>` + observedOrderSQL("c.observed_at") + ` OR (` +
	observedOrderSQL("newer.observed_at") + `=` + observedOrderSQL("c.observed_at") + ` AND newer.id>c.id)))`

// supersedingSceneObservationSQL is true when the observation c replaces its
// provider's older ones of the same field: every one does, except an empty
// description (latestNonEmptySceneDescriptionSQL).
const supersedingSceneObservationSQL = `(c.field_name NOT IN ('details','description')
			OR (jsonb_typeof(velvet_try_jsonb(c.value_json))='string'
			AND regexp_replace(velvet_try_jsonb(c.value_json) #>> '{}', '^\s+|\s+$', '', 'g')<>''))`

// currentSceneProviderClaimsSQL is a claims source (alias it c) of the
// observations that where (a condition on c) selects, without those a newer one
// replaces. It keeps the rows latestSceneProviderObservationSQL keeps, and of
// descriptions those latestNonEmptySceneDescriptionSQL keeps.
//
// where must select whole groups, by scene, field or provider. A condition on a value or a time would hide the
// observation that replaces another; put it outside.
//
// Each observation is read once and compared in memory. They are spread over
// the whole table, a page of storage each, and a comparison in SQL per row
// would fetch them one after the other.
func currentSceneProviderClaimsSQL(where string) string {
	return `(SELECT * FROM (SELECT c.id,c.scene_id,c.provider_id,c.field_name,c.value_json,c.authority,c.confidence,c.observed_at,
			COALESCE(bool_or(` + supersedingSceneObservationSQL + `) OVER (PARTITION BY c.scene_id,c.provider_id,c.field_name
				ORDER BY ` + observedOrderSQL("c.observed_at") + ` DESC,c.id DESC
				ROWS BETWEEN UNBOUNDED PRECEDING AND 1 PRECEDING),false) replaced
			FROM scene_provider_metadata_claims c WHERE ` + where + `) observations WHERE NOT replaced)`
}

// observedOrderSQL is SQL whose text order is the time order of a stored
// observation time (column).
//
// Observation times are stored by formatTime as RFC 3339 UTC text with a
// fraction of 0 to 9 digits, trailing zeros dropped ("…:00Z", "…:00.1Z",
// "…:00.123456789Z"), so their own text order is not time order:
// "…:00.1Z" sorts before "…:00Z" although it is later. The key is the
// fixed-width "YYYY-MM-DDTHH:MM:SS" followed by the fraction padded to nine
// digits, exact to the nanosecond, and needs no parsing or driver-specific
// function. It reads every stored row correctly, old and new, so nothing is
// rewritten.
func observedOrderSQL(column string) string {
	return "(substr(" + column + ",1,19)||substr(rtrim(substr(" + column + ",21),'Z')||'000000000',1,9))"
}

// observedOrderKey is the key observedOrderSQL computes for a time stored by
// formatTime: the whole seconds, then the fraction as nine digits.
func observedOrderKey(value time.Time) string {
	value = value.UTC()
	return value.Format("2006-01-02T15:04:05") + fmt.Sprintf("%09d", value.Nanosecond())
}

// newerObservationSQL is a predicate that is true when the observation in
// column candidate is later in time than the one in column current.
func newerObservationSQL(candidate, current string) string {
	return observedOrderSQL(candidate) + ">" + observedOrderSQL(current)
}

// hydrateSceneMetadata resolves a bounded page of scenes in bulk, with one
// statement per family whatever the page size: scene-provider claims fill
// release date, studio code, director and URLs, and the description when no
// assisted description was resolved first; then scene overrides replace
// whatever they name.
func (database *Database) hydrateSceneMetadata(ctx context.Context, scenes []Scene) error {
	if len(scenes) == 0 {
		return nil
	}
	sceneIDs := make([]any, len(scenes))
	byID := make(map[string]*Scene, len(scenes))
	for i := range scenes {
		sceneIDs[i] = scenes[i].ID
		byID[scenes[i].ID] = &scenes[i]
		scenes[i].URLs = []string{}
		scenes[i].CustomFields = map[string]string{}
		scenes[i].MetadataOverrides = []string{}
	}
	if err := database.resolveSceneProviderClaims(ctx, sceneIDs, byID, sceneProviderClaimFields); err != nil {
		return err
	}
	return database.applySceneOverrides(ctx, sceneIDs, byID)
}

// sceneProviderClaimFields are the claim fields a scene shows.
var sceneProviderClaimFields = []string{"details", "description", "release_date", "code", "director", "urls"}

// resolveSceneProviderClaims applies the scene-provider family to a page.
// Claims arrive best-ranked first and the first usable value wins each field;
// an empty or invalid value never hides another provider's useful one. URLs
// are additive across providers. Only the claims of the named fields are read: a scene can have hundreds, each on a
// page of its own.
func (database *Database) resolveSceneProviderClaims(ctx context.Context, sceneIDs []any, byID map[string]*Scene,
	fields []string) error {
	unexpired, expiryArguments := unexpiredClaimSQL(sceneProviderClaimExpiry, "p", "c", database.claimResolutionNow())
	ids := make([]string, len(sceneIDs))
	for index, id := range sceneIDs {
		ids[index] = id.(string)
	}
	// The empty ID finds nothing. The OR leaves PostgreSQL only the bitmap scan, which knows all the pages it needs and
	// can fetch them side by side; a plain index scan waits for each in turn, and is estimated to cost the same. The IDs
	// are an array because PostgreSQL 18 joins two plain comparisons, as a list of one scene would be, into one again.
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT c.scene_id,c.field_name,c.value_json,`+filmProviderSQL("p")+`
		FROM `+currentSceneProviderClaimsSQL(`(c.scene_id=ANY(?::varchar[]) OR c.scene_id='')
			AND c.field_name IN ('`+strings.Join(fields, `','`)+`')`)+` c
		JOIN metadata_providers p ON p.id=c.provider_id
		WHERE `+unexpired+`
		ORDER BY `+sceneProviderClaimRankOrder), append([]any{ids}, expiryArguments...)...)
	if err != nil {
		return fmt.Errorf("resolve scene metadata: %w", err)
	}
	defer rows.Close()
	seenURLs := map[string]map[string]struct{}{}
	for rows.Next() {
		var sceneID, field, encoded string
		var filmOnly bool
		if err := rows.Scan(&sceneID, &field, &encoded, &filmOnly); err != nil {
			return fmt.Errorf("scan scene metadata claim: %w", err)
		}
		scene := byID[sceneID]
		// Keep stored provenance across reclassification, but never display
		// TMDB fields on a non-film. All readers resolve the type first.
		if filmOnly && scene.ContentType != "film" {
			continue
		}
		if field == "urls" {
			seen := seenURLs[sceneID]
			if seen == nil {
				seen = map[string]struct{}{}
				seenURLs[sceneID] = seen
			}
			scene.URLs = appendSceneURLs(scene.URLs, sceneClaimURLs(encoded), seen)
			continue
		}
		acceptSceneProviderClaim(scene, field, encoded)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scene metadata claims: %w", err)
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close scene metadata claims: %w", err)
	}
	return nil
}

// acceptSceneProviderClaim takes a ranked scalar while its field is unset
// and its value is a usable, non-empty string.
func acceptSceneProviderClaim(scene *Scene, field, encoded string) {
	var value string
	if json.Unmarshal([]byte(encoded), &value) != nil {
		return
	}
	value = strings.TrimSpace(value)
	if value == "" {
		return
	}
	switch field {
	case "details", "description":
		if scene.Description == "" && len(value) <= 20000 {
			scene.Description = value
		}
	case "release_date":
		if _, err := time.Parse("2006-01-02", value); err == nil && scene.ReleaseDate == "" {
			scene.ReleaseDate = value
		}
	case "code":
		if scene.StudioCode == "" && len(value) <= 500 {
			scene.StudioCode = value
		}
	case "director":
		if scene.Director == "" && len(value) <= 500 {
			scene.Director = value
		}
	}
}

// Scene overrides.

// applySceneOverrides replaces resolved values with the operator's scene
// overrides. An override may be empty, such as an empty URL list or
// description, and still replaces the resolved value.
func (database *Database) applySceneOverrides(ctx context.Context, sceneIDs []any, byID map[string]*Scene) error {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sceneIDs)), ",")
	overrides, err := database.sql.QueryContext(ctx, database.bind(`SELECT scene_id,field_name,value_json
		FROM scene_metadata_overrides WHERE scene_id IN (`+placeholders+`) ORDER BY field_name`), sceneIDs...)
	if err != nil {
		return fmt.Errorf("read scene overrides: %w", err)
	}
	defer overrides.Close()
	for overrides.Next() {
		var sceneID, field, value string
		if err := overrides.Scan(&sceneID, &field, &value); err != nil {
			return fmt.Errorf("scan scene metadata override: %w", err)
		}
		scene := byID[sceneID]
		var target any
		switch field {
		case "description":
			target = &scene.Description
		case "releaseDate":
			target = &scene.ReleaseDate
		case "studioCode":
			target = &scene.StudioCode
		case "director":
			target = &scene.Director
		case "urls":
			target = &scene.URLs
		case "customFields":
			target = &scene.CustomFields
		default:
			continue
		}
		if err := json.Unmarshal([]byte(value), target); err != nil {
			return fmt.Errorf("decode scene override: %w", err)
		}
		if field == "urls" {
			scene.URLs = appendSceneURLs(scene.URLs[:0], scene.URLs, map[string]struct{}{})
		}
		scene.MetadataOverrides = append(scene.MetadataOverrides, field)
	}
	if err := overrides.Err(); err != nil {
		return fmt.Errorf("iterate scene metadata overrides: %w", err)
	}
	return nil
}

// Assisted scene claim family.

// assistedSceneClaimRankOrder ranks assisted claims (filename parsing, Auto
// Tag): authority, then confidence, then the newest creation time, then the
// highest id. Assisted claims are curation evidence with no observation time,
// and they never expire.
const assistedSceneClaimRankOrder = `claim.authority DESC,claim.confidence DESC,claim.created_at DESC,claim.id DESC`

// assistedSceneDescriptionSQL is the one fragment browse summaries and scene
// detail resolve an assisted description with: the best-ranked assisted
// description claim's value_json for the scene that sceneRef names (a column
// or a placeholder), or ” when there is none. The best-ranked claim is taken
// as is, so an empty one hides lower assisted claims.
func assistedSceneDescriptionSQL(sceneRef string) string {
	return `COALESCE((SELECT claim.value_json FROM scene_metadata_claims claim WHERE claim.scene_id=` + sceneRef + `
			AND claim.field_name='description' ORDER BY ` + assistedSceneClaimRankOrder + ` LIMIT 1),'')`
}

// decodeAssistedSceneDescription decodes assistedSceneDescriptionSQL's value.
func decodeAssistedSceneDescription(encoded string) (string, error) {
	if encoded == "" {
		return "", nil
	}
	var description string
	if err := json.Unmarshal([]byte(encoded), &description); err != nil {
		return "", fmt.Errorf("decode scene description: %w", err)
	}
	return description, nil
}

// Scene title family.

// sceneTitleClaimExpiry is the expiry title publication applies.
var sceneTitleClaimExpiry = providerExpiryPolicies

// sceneTitleClaimRankOrder ranks every stored scene-provider title claim:
// authority, then confidence, then the most recent observation, then provider
// id and claim id. Unlike the scene-provider family it does not first reduce
// each provider to its latest observation. Observation times order as time
// (observedOrderSQL).
var sceneTitleClaimRankOrder = `authority DESC,confidence DESC,` + observedOrderSQL("observed_at") + ` DESC,provider_id,id`

// sceneTitleClaim is one usable, unexpired provider title claim.
type sceneTitleClaim struct {
	title, providerKey, id string
	authority              int64
	confidence             float64
	observed               time.Time
}

// reconcileSceneProviderTitleTx publishes the provider title into the scene
// while the scene is untouched (created_at=updated_at) and reports whether
// the scene's title changed. Publishing leaves updated_at alone, so the scene
// stays untouched and later claims keep publishing; once an operator edits
// the scene, its title is theirs. With no usable unexpired title the scene
// keeps whatever title it has: a published title is scene data, so expiry
// never withdraws it. sceneTitleChooser decides what is published.
func (database *Database) reconcileSceneProviderTitleTx(ctx context.Context, tx *sql.Tx, sceneID string) (bool, error) {
	return database.publishSceneProviderTitleTx(ctx, tx, sceneID)
}

// publishSceneProviderTitleTx is reconcileSceneProviderTitleTx, which the
// background title pass also calls with its bounded context.
func (database *Database) publishSceneProviderTitleTx(ctx context.Context, tx *sql.Tx, sceneID string) (bool, error) {
	unexpired, expiryArguments := unexpiredClaimSQL(sceneTitleClaimExpiry, "p", "c", database.claimResolutionNow())
	var chooser sceneTitleChooser
	err := database.eachRowTx(ctx, tx, `SELECT value_json,authority,confidence,observed_at,
		(SELECT provider_key FROM metadata_providers WHERE metadata_providers.id=c.provider_id),id
		FROM scene_provider_metadata_claims c WHERE scene_id=? AND field_name='title'
		AND EXISTS (SELECT 1 FROM metadata_providers p WHERE p.id=c.provider_id AND `+unexpired+` AND `+metadataEligibleSQL("p", "c.scene_id")+`)
		ORDER BY `+sceneTitleClaimRankOrder, append([]any{sceneID}, expiryArguments...), func(rows *sql.Rows) (bool, error) {
		var encoded, observed string
		var claim sceneTitleClaim
		if err := rows.Scan(&encoded, &claim.authority, &claim.confidence, &observed, &claim.providerKey,
			&claim.id); err != nil {
			return false, fmt.Errorf("scan scene title claim: %w", err)
		}
		title, ok := usableSceneTitle(encoded)
		if !ok {
			return true, nil
		}
		claim.title = title
		var err error
		if claim.observed, err = parseTime(observed); err != nil {
			return false, fmt.Errorf("read scene title claim observation: %w", err)
		}
		return chooser.offer(claim), nil
	})
	if err != nil {
		return false, fmt.Errorf("list scene title claims: %w", err)
	}
	providerTitle := chooser.title()
	if providerTitle == "" {
		return false, nil
	}
	if sceneTitleChosen != nil {
		sceneTitleChosen(sceneID, providerTitle)
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE scenes SET title=?
		WHERE id=? AND created_at=updated_at AND title<>?`), providerTitle, sceneID, providerTitle)
	if err != nil {
		return false, fmt.Errorf("publish provider scene title: %w", err)
	}
	changed, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("read published scene title count: %w", err)
	}
	return changed > 0, nil
}

// sceneTitleChosen, when set by a test, runs after a scene's title is chosen
// and before it is written.
var sceneTitleChosen func(sceneID, title string)

// sceneTitleChooser chooses the title to publish from usable claims offered
// best-ranked first (sceneTitleClaimRankOrder), keeping only the winner and
// the chosen spelling.
//
// The best-ranked claim decides which title the scene has, as before. Its
// spelling is chosen among the claims with the same name match key
// (namekey.Key: case, quote and dash styles, spacing, trailing punctuation),
// so providers that disagree only on those details publish one spelling
// whatever order they wrote in: the highest authority, then confidence, then
// the lowest provider key (the scene-provider family's provider order), then
// that provider's latest observation and the highest claim id. Observation
// time orders only one provider's own spellings, never one provider against
// another.
//
// Only claims ranked equal to the winner on authority and confidence can be
// preferred to it, and they arrive straight after it, so offer reports false
// at the first lower-ranked claim and the caller stops reading.
type sceneTitleChooser struct {
	started bool
	key     string
	winner  sceneTitleClaim
	chosen  sceneTitleClaim
}

func (chooser *sceneTitleChooser) offer(claim sceneTitleClaim) bool {
	if !chooser.started {
		chooser.started, chooser.key, chooser.winner, chooser.chosen = true, namekey.Key(claim.title), claim, claim
		return true
	}
	if claim.authority != chooser.winner.authority || claim.confidence != chooser.winner.confidence {
		return false
	}
	if preferredSceneTitleSpelling(claim, chooser.chosen) && namekey.Key(claim.title) == chooser.key {
		chooser.chosen = claim
	}
	return true
}

// title is the chosen title, or "" when no claim was offered.
func (chooser *sceneTitleChooser) title() string {
	return chooser.chosen.title
}

// preferredSceneTitleSpelling reports whether candidate's spelling is
// preferred to current's among title claims with the same match key.
func preferredSceneTitleSpelling(candidate, current sceneTitleClaim) bool {
	switch {
	case candidate.authority != current.authority:
		return candidate.authority > current.authority
	case candidate.confidence != current.confidence:
		return candidate.confidence > current.confidence
	case candidate.providerKey != current.providerKey:
		return candidate.providerKey < current.providerKey
	case !candidate.observed.Equal(current.observed):
		return candidate.observed.After(current.observed)
	default:
		return candidate.id > current.id
	}
}

// usableSceneTitle is a title claim's trimmed value when it is a non-empty
// string of at most 500 bytes; any other claim is skipped for the next one.
func usableSceneTitle(encoded string) (string, bool) {
	var value string
	if json.Unmarshal([]byte(encoded), &value) != nil {
		return "", false
	}
	value = strings.TrimSpace(value)
	return value, value != "" && len(value) <= 500
}

// Relationship claim family.

// pinAssistedRelationshipClaimTx records one assisted relationship claim when
// its preview is applied and pins its effect there; relationship claims are
// never ranked or resolved at read time. It reports whether a claim and a
// relationship were created:
//   - evidence already claimed for this scene and entity is a no-op, so a
//     relationship an operator removed after an earlier apply is never
//     recreated;
//   - otherwise the relationship is appended after the scene's existing ones
//     of that kind only when it is absent now and was absent when the preview
//     was taken, so a removal made after the preview stands;
//   - the claim always records whether this apply created the relationship.
func (database *Database) pinAssistedRelationshipClaimTx(ctx context.Context, transaction *sql.Tx,
	jobID, previewID, parser, parserVersion, actor string, proposal assistedApplyProposal,
	evidenceJSON []byte) (bool, bool, error) {
	var relationshipCreated bool
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT relationship_created
		FROM scene_catalog_entity_claims
		WHERE scene_id = ? AND entity_id = ? AND provider = ? AND provider_version = ?
		AND evidence_digest = ?`), proposal.sceneID, proposal.targetID, parser, parserVersion,
		proposal.evidence.InputDigest).Scan(&relationshipCreated)
	if err == nil {
		// The claim already exists, so this application created neither a claim nor a
		// relationship. In particular, do not report or recreate a relationship that
		// an administrator removed after an earlier assisted application.
		return false, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return false, false, fmt.Errorf("find assisted relationship claim: %w", err)
	}
	var relationshipCount int
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_entity_relationships
		WHERE scene_id = ? AND entity_id = ?`), proposal.sceneID, proposal.targetID).
		Scan(&relationshipCount); err != nil {
		return false, false, fmt.Errorf("find assisted relationship: %w", err)
	}
	// Filename parsing and Auto Tag match automatically, so they never add
	// back an entity an operator removed from the scene by hand. A link
	// they add is the operator's, who applied the preview: it reads as
	// manual.
	removed, err := database.sceneLinkRemovedTx(ctx, transaction, proposal.sceneID, proposal.targetID)
	if err != nil {
		return false, false, err
	}
	if relationshipCount == 0 && !proposal.relationshipPresent && !removed {
		var nextPosition int64
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(relationship.position), -1) + 1
			FROM scene_entity_relationships relationship JOIN catalog_entities entity
			ON entity.id = relationship.entity_id WHERE relationship.scene_id = ?
			AND entity.kind = (SELECT kind FROM catalog_entities WHERE id = ?)`),
			proposal.sceneID, proposal.targetID).Scan(&nextPosition); err != nil {
			return false, false, fmt.Errorf("find assisted relationship position: %w", err)
		}
		if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
			(scene_id, entity_id, position) VALUES (?, ?, ?)`), proposal.sceneID,
			proposal.targetID, nextPosition); err != nil {
			return false, false, fmt.Errorf("create assisted relationship: %w", err)
		}
		if err := database.recordSceneLinkManualTx(ctx, transaction, proposal.sceneID, proposal.targetID,
			time.Now().UTC()); err != nil {
			return false, false, err
		}
		if err := database.sceneTagsChangedTx(ctx, transaction, proposal.sceneID, proposal.targetID); err != nil {
			return false, false, err
		}
		relationshipCreated = true
	}
	id, err := newUUID()
	if err != nil {
		return false, false, fmt.Errorf("create assisted relationship claim identifier: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO scene_catalog_entity_claims
		(id, scene_id, entity_id, provider, provider_version, evidence_json, evidence_digest,
		confidence, relationship_created, preview_id, job_id, actor, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), id, proposal.sceneID, proposal.targetID,
		parser, parserVersion, string(evidenceJSON), proposal.evidence.InputDigest, proposal.confidence,
		relationshipCreated, previewID, jobID, actor, formatTime(time.Now().UTC())); err != nil {
		return false, false, fmt.Errorf("create assisted relationship claim: %w", err)
	}
	return true, relationshipCreated, nil
}
