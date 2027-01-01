package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/namekey"
)

// Scene-data linking. Applying a scene's provider claims links
// the studio, performers and tags the provider names. Each named identity is
// matched to a local entity, then linked, created, or held for Match Review:
//
//   - the provider's alias, then for stash-box performers and studios the
//     endpoint-scoped alias a Stash import recorded;
//   - a studio with websites: one studio with the same dedicated website;
//   - an exact name matched once, then a local AKA matched once.
//     Tags match on their exact name only. Two or more local entities with
//     the name, or failing that the AKA, are a tie: a studio or performer tie
//     awaits Match Review, and a tag tie is skipped;
//   - nothing matched: a new entity.
//
// A different studio awaits Match Review unless the same provider
// owns the current studio link.
//
// The decision tables are in decideSceneLinkReviewTx. Links are added in
// linkSceneProviderEntityTx, which records the provider as each link's source
// and skips an entity an operator removed from the scene (link provenance,
// scene_link_provenance.go).

// providerIdentityMatch is what matchProviderIdentityTx found for a provider
// identity: one local entity, a tie, or nothing.
type providerIdentityMatch struct {
	entityID string
	// aliased reports that entityID already holds the provider's alias.
	aliased bool
	// importedAlias is identity evidence under Stash's endpoint namespace.
	importedAlias bool
	// ties are the local entities that share the name, sorted.
	ties []string
	// wrongKind reports that the provider's alias belongs to an entity of
	// another kind.
	wrongKind bool
}

func providerIdentityNamespace(provider MetadataProvider, identity sceneProviderIdentity) string {
	if identity.namespace != "" {
		return identity.namespace
	}
	return provider.Key
}

func (identity sceneProviderIdentity) isTMDBCastPerson(provider MetadataProvider) bool {
	kind := string(identity.kind)
	return provider.IsTMDBPerson(kind) && providerIdentityNamespace(provider, identity) == provider.IdentityNamespace(kind)
}

// StashBoxEndpointNamespace is the alias namespace a Stash import records
// for a stash-box identity of kind (scene, performer, studio) on endpoint's
// host, or "" when the endpoint has no host.
func StashBoxEndpointNamespace(endpoint, kind string) string {
	host := metadataProviderEndpointHost(endpoint)
	if host == "" {
		return ""
	}
	return "stash-box:" + host + ":" + kind
}

func (database *Database) catalogAliasOwnerTx(ctx context.Context, tx *sql.Tx, libraryID, namespace,
	externalID string) (string, error) {
	var owner string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
		WHERE library_id=? AND namespace=? AND external_id=?`), libraryID, namespace, externalID).Scan(&owner)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return "", fmt.Errorf("resolve provider identity alias: %w", err)
	}
	return owner, nil
}

// matchProviderIdentityTx finds the local entity a provider identity names,
// without writing anything.
func (database *Database) matchProviderIdentityTx(ctx context.Context, tx *sql.Tx, libraryID string,
	provider MetadataProvider, identity sceneProviderIdentity) (providerIdentityMatch, error) {
	namespace := providerIdentityNamespace(provider, identity)
	owner, err := database.catalogAliasOwnerTx(ctx, tx, libraryID, namespace, identity.externalID)
	if err != nil {
		return providerIdentityMatch{}, err
	}
	if owner != "" {
		entity, err := database.getCatalogEntityTx(ctx, tx, owner)
		if err != nil {
			return providerIdentityMatch{}, err
		}
		return providerIdentityMatch{entityID: owner, aliased: true, wrongKind: entity.Kind != identity.kind}, nil
	}
	if (identity.kind == CatalogEntityStudio || identity.kind == CatalogEntityPerformer) && namespace == provider.Key &&
		provider.claimAdapter() == MetadataProviderAdapterStashBox {
		// A Stash import records these IDs under the endpoint namespace.
		if imported := StashBoxEndpointNamespace(provider.Endpoint, string(identity.kind)); imported != "" {
			owner, err := database.catalogAliasOwnerTx(ctx, tx, libraryID, imported, identity.externalID)
			if err != nil {
				return providerIdentityMatch{}, err
			}
			if owner != "" {
				entity, err := database.getCatalogEntityTx(ctx, tx, owner)
				if err != nil {
					return providerIdentityMatch{}, err
				}
				if entity.Kind == identity.kind {
					return providerIdentityMatch{entityID: owner, importedAlias: true}, nil
				}
			}
		}
	}
	// A DistinctIdentity provider's names are display labels, not
	// cross-provider identity evidence: it reuses only its own alias.
	if provider.Capabilities().DistinctIdentity {
		return providerIdentityMatch{}, nil
	}
	var excluded map[string]bool
	if identity.kind == CatalogEntityStudio && len(identity.urls) > 0 {
		var match string
		match, excluded, err = database.findStudioByWebsiteTx(ctx, tx, libraryID, namespace, identity)
		if err != nil {
			return providerIdentityMatch{}, err
		}
		if match != "" {
			return providerIdentityMatch{entityID: match}, nil
		}
	}
	names, err := database.entitiesNamedTx(ctx, tx, libraryID, identity.kind, identity.name)
	if err != nil {
		return providerIdentityMatch{}, err
	}
	if excluded, err = database.excludeOtherProviderIdentitiesTx(ctx, tx, libraryID, provider, identity, names, excluded); err != nil {
		return providerIdentityMatch{}, err
	}
	if match, found, err := database.corroboratedMatchTx(ctx, tx, identity, names, excluded); err != nil || found {
		return match, err
	}
	if identity.kind == CatalogEntityTag {
		return providerIdentityMatch{}, nil
	}
	akas, err := database.entitiesWithAKATx(ctx, tx, libraryID, identity.kind, identity.name)
	if err != nil {
		return providerIdentityMatch{}, err
	}
	if excluded, err = database.excludeOtherProviderIdentitiesTx(ctx, tx, libraryID, provider, identity, akas, excluded); err != nil {
		return providerIdentityMatch{}, err
	}
	match, _, err := database.corroboratedMatchTx(ctx, tx, identity, akas, excluded)
	return match, err
}

// corroboratedMatchTx is singleOrTie for the name or AKA candidates of an identity, but a single
// performer is matched only with the corroboration a merge needs (ThePornDB's
// "Corinne", on a scene of her own, went to Quill Fenwick only because Quinn's alias is "Corinne").
// A scene apply's corroboration is the scene: the performer must already be on it (or removed from
// it by an operator, whose removal then holds). Otherwise it matches nothing, the identity becomes a
// performer of its own, and the identity check compares the two. Several candidates stay a tie for
// an operator to decide in Match Review, as before; other kinds match as before.
func (database *Database) corroboratedMatchTx(ctx context.Context, tx *sql.Tx, identity sceneProviderIdentity,
	candidates []string, excluded map[string]bool) (providerIdentityMatch, bool, error) {
	match, found := singleOrTie(candidates, excluded)
	if !found || identity.kind != CatalogEntityPerformer || len(match.ties) > 0 {
		return match, found, nil
	}
	onScene, err := database.performersOnTheSceneTx(ctx, tx, identity, []string{match.entityID})
	if err != nil || len(onScene) == 0 {
		return providerIdentityMatch{}, false, err
	}
	return match, true, nil
}

// performersOnTheSceneTx keeps the candidates the scene a performer identity is applied on already
// links, or an operator removed from it: a removed performer is still the one the
// provider names, so the removal holds rather than a new performer being linked in its place.
func (database *Database) performersOnTheSceneTx(ctx context.Context, tx *sql.Tx, identity sceneProviderIdentity,
	candidates []string) ([]string, error) {
	ids := []any{identity.sceneID}
	for _, id := range candidates {
		if id != "" {
			ids = append(ids, id)
		}
	}
	if identity.sceneID == "" || len(ids) == 1 {
		return nil, nil
	}
	args := append(append([]any{}, ids...), sceneLinkEveryProvider, sceneLinkTarget)
	args = append(args, ids...)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT entity_id FROM scene_entity_relationships
		WHERE scene_id = ? AND entity_id IN (`+placeholderList(len(ids)-1)+`)
		UNION SELECT entity_id FROM catalog_manual_relationship_rejections
		WHERE extension_id = ? AND target_kind = ? AND target_id = ? AND entity_id IN (`+placeholderList(len(ids)-1)+`)
		ORDER BY 1`), args...)
	if err != nil {
		return nil, fmt.Errorf("find performers on the scene: %w", err)
	}
	return scanStrings(rows, nil)
}

// A name or AKA cannot override a TMDB review or attach a second TMDB or
// StashDB person. StashDB redirects still attach through the record's own apply.
func (database *Database) excludeOtherProviderIdentitiesTx(ctx context.Context, tx *sql.Tx, libraryID string,
	provider MetadataProvider, identity sceneProviderIdentity, candidates []string, excluded map[string]bool) (map[string]bool, error) {
	if identity.kind != CatalogEntityPerformer || len(candidates) == 0 {
		return excluded, nil
	}
	if identity.isTMDBCastPerson(provider) {
		ids, err := database.conflictingTMDBCastTx(ctx, tx, libraryID, candidates, identity.externalID)
		if err != nil {
			return nil, err
		}
		if excluded == nil {
			excluded = map[string]bool{}
		}
		for _, id := range ids {
			excluded[id] = true
		}
		return excluded, nil
	}
	stash := false
	for _, namespace := range append(providerIdentityNamespaces(provider, identity.kind), providerIdentityNamespace(provider, identity)) {
		stash = stash || PerformerIDProvider(namespace) == strictIDProvider
	}
	if !stash {
		return excluded, nil
	}
	args := []any{libraryID, identity.externalID}
	for _, candidate := range candidates {
		args = append(args, candidate)
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT entity_id, namespace FROM catalog_entity_aliases
		WHERE library_id = ? AND external_id <> ? AND entity_id IN (`+placeholderList(len(candidates))+`)`), args...)
	if err != nil {
		return nil, fmt.Errorf("find records holding another provider ID: %w", err)
	}
	defer rows.Close()
	if excluded == nil {
		excluded = map[string]bool{}
	}
	for rows.Next() {
		var id, namespace string
		if err := rows.Scan(&id, &namespace); err != nil {
			return nil, err
		}
		if PerformerIDProvider(namespace) == strictIDProvider {
			excluded[id] = true
		}
	}
	return excluded, rows.Err()
}

// singleOrTie is one match, a tie, or (found false) nothing, once excluded
// entities are left out.
func singleOrTie(ids []string, excluded map[string]bool) (providerIdentityMatch, bool) {
	kept := make([]string, 0, len(ids))
	for _, id := range ids {
		if !excluded[id] && !slices.Contains(kept, id) {
			kept = append(kept, id)
		}
	}
	slices.Sort(kept)
	switch len(kept) {
	case 0:
		return providerIdentityMatch{}, false
	case 1:
		return providerIdentityMatch{entityID: kept[0]}, true
	}
	return providerIdentityMatch{ties: kept}, true
}

// matchKeyLimit bounds the local entities a tie item lists for the operator.
// Matching itself always reads every candidate.
const matchKeyLimit = 20

func (database *Database) entitiesNamedTx(ctx context.Context, tx *sql.Tx, libraryID string, kind CatalogEntityKind,
	name string) ([]string, error) {
	// Names compare on the shared match key. Every match is read: a
	// truncated list could look unique once website evidence rules some
	// out. Until every key is current (BackfillNameMatchKeys), a stored key
	// may be missing or from an older namekey.Version, so every entity of
	// the kind is compared by its name instead.
	key := namekey.Key(name)
	if key == "" {
		return nil, nil
	}
	ready, err := database.nameMatchKeysReady(ctx, tx)
	if err != nil {
		return nil, err
	}
	query, arguments := `SELECT id,name,NULL FROM catalog_entities WHERE library_id=? AND kind=? ORDER BY id`,
		[]any{libraryID, kind}
	if ready {
		query = `SELECT id,name,match_key FROM catalog_entities WHERE library_id=? AND kind=? AND match_key=? ORDER BY id`
		arguments = append(arguments, key)
	}
	rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("find provider identity by name: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, entityName string
		var matchKey sql.NullString
		if err := rows.Scan(&id, &entityName, &matchKey); err != nil {
			return nil, fmt.Errorf("scan provider identity by name: %w", err)
		}
		if (matchKey.Valid && matchKey.String == key) || (!matchKey.Valid && namekey.Key(entityName) == key) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider identity by name: %w", err)
	}
	return ids, nil
}

// entitiesWithAKATx lists the local entities of kind with name among their
// AKAs, compared on the shared match key. An entity's AKAs are its
// operator's aliases override when it has one, and otherwise the aliases
// claims Claim Resolution could use: the provider is in the library and no
// expiry policy has expired the claim (entity family). Once every value is
// keyed the lookup reads the key tables; until then it decodes every aliases
// value, so JSON escapes and Unicode case never hide a collision.
func (database *Database) entitiesWithAKATx(ctx context.Context, tx *sql.Tx, libraryID string, kind CatalogEntityKind,
	name string) ([]string, error) {
	key := namekey.Key(name)
	if key == "" {
		return nil, nil
	}
	ready, err := database.nameMatchKeysReady(ctx, tx)
	if err != nil {
		return nil, err
	}
	unexpired, expiryArguments := unexpiredClaimSQL(entityClaimExpiry, "p", "c", database.claimResolutionNow())
	claimKey, overrideKey := "", ""
	arguments := []any{libraryID, kind}
	if ready {
		claimKey, overrideKey = `JOIN metadata_claim_match_keys k ON k.claim_id=c.id AND k.match_key=?`,
			`JOIN metadata_override_match_keys k ON k.override_id=o.id AND k.match_key=?`
		arguments = []any{key, libraryID, kind}
	}
	arguments = append(arguments, expiryArguments...)
	if ready {
		arguments = append(arguments, key)
	}
	arguments = append(arguments, libraryID, kind)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT c.entity_id, c.value_json FROM relational_metadata_claims c
		`+claimKey+`
		JOIN catalog_entities e ON e.id=c.entity_id
		JOIN metadata_providers p ON p.library_id=e.library_id AND p.provider_key=c.provider
		WHERE c.field_name='aliases' AND e.library_id=? AND e.kind=? AND `+unexpired+`
		AND NOT EXISTS (SELECT 1 FROM metadata_overrides active WHERE active.entity_id=c.entity_id
			AND active.field_name='aliases' AND active.active_key='active')
		UNION ALL
		SELECT o.entity_id, o.value_json FROM metadata_overrides o `+overrideKey+`
		JOIN catalog_entities e ON e.id=o.entity_id
		WHERE o.field_name='aliases' AND o.active_key='active' AND e.library_id=? AND e.kind=?`),
		arguments...)
	if err != nil {
		return nil, fmt.Errorf("find provider identity by aka: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id, value string
		if err := rows.Scan(&id, &value); err != nil {
			return nil, fmt.Errorf("scan provider identity by aka: %w", err)
		}
		if !slices.Contains(ids, id) && (ready || slices.Contains(akaMatchKeys(value), key)) {
			ids = append(ids, id)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate provider identity by aka: %w", err)
	}
	return ids, nil
}

// publishProviderIdentityTx makes match the provider identity's local
// entity: it creates one when nothing matched, adds the provider's alias when
// the entity lacks it, and records the identity claims. It reports whether
// it created the entity.
func (database *Database) publishProviderIdentityTx(ctx context.Context, tx *sql.Tx, libraryID string,
	provider MetadataProvider, identity sceneProviderIdentity, match providerIdentityMatch, now time.Time) (string, bool, error) {
	namespace := providerIdentityNamespace(provider, identity)
	if match.entityID == "" {
		entityID, created, _, err := database.createProviderIdentityTx(ctx, tx, libraryID, namespace, provider, identity, now)
		return entityID, created, err
	}
	if !match.aliased {
		if err := database.insertCatalogEntityAlias(ctx, tx, match.entityID, CreateCatalogEntityAliasParams{
			Namespace: namespace, ExternalID: identity.externalID}, now); err != nil {
			return "", false, err
		}
		if identity.isTMDBCastPerson(provider) {
			if err := database.enrollLinkedTMDBPerformerTx(ctx, tx, provider, match.entityID, now); err != nil {
				return "", false, err
			}
		}
	}
	if err := database.ensureProviderIdentityClaimsTx(ctx, tx, match.entityID, provider, identity, now); err != nil {
		return "", false, err
	}
	return match.entityID, false, nil
}

// resolveProviderIdentityTx matches and publishes a provider identity in one
// step. It reports a conflict, and writes nothing, for a tie or an alias of
// another kind.
func (database *Database) resolveProviderIdentityTx(ctx context.Context, tx *sql.Tx, libraryID string,
	provider MetadataProvider, identity sceneProviderIdentity, now time.Time) (string, bool, bool, error) {
	match, err := database.matchProviderIdentityTx(ctx, tx, libraryID, provider, identity)
	if err != nil {
		return "", false, false, err
	}
	if match.wrongKind || len(match.ties) > 0 {
		return "", false, true, nil
	}
	entityID, created, err := database.publishProviderIdentityTx(ctx, tx, libraryID, provider, identity, match, now)
	return entityID, created, false, err
}

// currentSceneLinkObservationsTx identifies the observation that can change
// each link field. The caller holds the library identity lock and has stored
// the submitted claims on the canonical scene.
func (database *Database) currentSceneLinkObservationsTx(ctx context.Context, tx *sql.Tx, sceneID, providerID string,
	fields []string) (map[string]sceneLinkObservation, error) {
	args := append([]any{sceneID, providerID}, stringArgs(fields)...)
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT DISTINCT ON (field_name) field_name, evidence_digest, observed_at
		FROM scene_provider_metadata_claims WHERE scene_id=? AND provider_id=? AND field_name IN (`+placeholders(len(fields))+`)
		ORDER BY field_name, `+observedOrderSQL("observed_at")+` DESC, id DESC`), args...)
	if err != nil {
		return nil, fmt.Errorf("read latest scene link observations: %w", err)
	}
	defer rows.Close()
	observations := make(map[string]sceneLinkObservation, len(fields))
	for rows.Next() {
		var field string
		var observation sceneLinkObservation
		if err := rows.Scan(&field, &observation.digest, &observation.observedAt); err != nil {
			return nil, fmt.Errorf("scan latest scene link observation: %w", err)
		}
		observations[field] = observation
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate latest scene link observations: %w", err)
	}
	return observations, nil
}

type sceneLinkObservation struct{ digest, observedAt string }

func (database *Database) reconcileSceneProviderIdentitiesTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sceneID, libraryID string, values []ProviderMetadataClaim, digests []string, now time.Time) (sceneProviderIdentityResult, error) {
	result := sceneProviderIdentityResult{}
	var fields []string
	for _, value := range values {
		if sceneLinkClaimKind(value.Field) != "" && !slices.Contains(fields, value.Field) {
			fields = append(fields, value.Field)
		}
	}
	if len(fields) == 0 {
		return result, nil
	}
	current, err := database.currentSceneLinkObservationsTx(ctx, tx, sceneID, provider.ID, fields)
	if err != nil {
		return result, err
	}
	var identities []sceneProviderIdentity
	var reported []CatalogEntityKind
	// Older observations remain evidence. Only an incoming observation that
	// matches the latest stored row can change this field's links.
	for index, value := range values {
		kind := sceneLinkClaimKind(value.Field)
		if kind == "" {
			continue
		}
		names, err := decodeSceneProviderIdentities([]ProviderMetadataClaim{value})
		if err != nil {
			return result, err
		}
		for nameIndex := range names {
			namespace, valid := sceneProviderIdentityNamespace(provider, names[nameIndex])
			if !valid {
				return result, ErrMetadataClaimInvalid
			}
			names[nameIndex].namespace, names[nameIndex].sceneID = namespace, sceneID
		}
		if current[value.Field] == (sceneLinkObservation{digests[index], formatTime(value.ObservedAt)}) {
			identities = append(identities, names...)
			reported = append(reported, kind)
			delete(current, value.Field)
		}
	}
	if len(reported) == 0 {
		return result, nil
	}
	existingStudios, err := database.sceneRelationshipIDsTx(ctx, tx, sceneID, CatalogEntityStudio)
	if err != nil {
		return result, err
	}
	decisions, err := database.sceneLinkDecisionsTx(ctx, tx, provider.ID, sceneID)
	if err != nil {
		return result, err
	}
	nextPosition := map[CatalogEntityKind]int{}
	for _, kind := range []CatalogEntityKind{CatalogEntityPerformer, CatalogEntityTag} {
		position, positionErr := database.nextSceneRelationshipPositionTx(ctx, tx, sceneID, kind)
		if positionErr != nil {
			return result, positionErr
		}
		nextPosition[kind] = position
	}
	// returned holds the local entities named in each current observation, so
	// links the provider added and no longer names can be marked.
	returned := map[CatalogEntityKind][]string{}
	for _, identity := range identities {
		if decisions.refuses(identity) {
			// The operator decided this scene doesn't take this provider
			// identity, whatever it resolves to now. A link the scene
			// already has to what it resolves to is still returned.
			refused, err := database.matchProviderIdentityTx(ctx, tx, libraryID, provider, identity)
			if err != nil {
				return result, err
			}
			for _, id := range append([]string{refused.entityID}, refused.ties...) {
				if id == "" {
					continue
				}
				linked, err := database.sceneLinkedTx(ctx, tx, sceneID, id)
				if err != nil {
					return result, err
				}
				if linked {
					returned[identity.kind] = append(returned[identity.kind], id)
				}
			}
			result.conflicts++
			continue
		}
		match, err := database.matchProviderIdentityTx(ctx, tx, libraryID, provider, identity)
		if err != nil {
			return result, err
		}
		if match.wrongKind {
			result.conflicts++
			continue
		}
		if match.entityID != "" {
			// An operator removed this entity from the scene: no provider
			// links it again.
			removed, err := database.sceneLinkRemovedTx(ctx, tx, sceneID, match.entityID)
			if err != nil {
				return result, err
			}
			if removed {
				// A combined scene can hold the link and a removal of it; the
				// provider still names it, so its link is still returned.
				linked, err := database.sceneLinkedTx(ctx, tx, sceneID, match.entityID)
				if err != nil {
					return result, err
				}
				if linked {
					returned[identity.kind] = append(returned[identity.kind], match.entityID)
				}
				result.removed++
				continue
			}
		}
		identified := match.aliased || match.importedAlias
		if match.entityID != "" && !identified {
			unattributed, err := database.sceneLinkUnattributedTx(ctx, tx, sceneID, match.entityID)
			if err != nil {
				return result, err
			}
			if unattributed {
				// Matching by name, AKA or website cannot attribute an imported link.
				// Publishing that match's alias would make a retry or repair treat
				// the same evidence as an independent provider ID.
				returned[identity.kind] = append(returned[identity.kind], match.entityID)
				continue
			}
		}
		for _, id := range match.ties {
			// A tie member the scene already links is what the provider
			// names, so that link is still returned.
			linked, err := database.sceneLinkedTx(ctx, tx, sceneID, id)
			if err != nil {
				return result, err
			}
			if linked {
				returned[identity.kind] = append(returned[identity.kind], id)
			}
		}
		if identity.kind == CatalogEntityStudio && len(existingStudios) > 0 {
			if len(match.ties) > 0 && sceneHoldsAny(existingStudios, match.ties) {
				// A tie stays a tie when the scene's studio is among the
				// tied studios: the operator says which one it is.
				raised, err := database.recordSceneLinkReviewTx(ctx, tx, provider, libraryID, sceneID,
					MetadataMatchKindStudioTie, identity, heldFirst(existingStudios, match.ties), now)
				if err != nil {
					return result, err
				}
				result.count(raised)
				continue
			}
			if len(match.ties) == 0 && !slices.Contains(existingStudios, match.entityID) {
				// A studio the same provider set is replaced by its new
				// studio.
				owned, err := database.sceneLinksOwnedByTx(ctx, tx, provider.ID, sceneID, existingStudios)
				if err != nil {
					return result, err
				}
				if owned {
					entityID, created, err := database.publishProviderIdentityTx(ctx, tx, libraryID, provider, identity,
						match, now)
					if err != nil {
						return result, err
					}
					if created {
						result.created++
					}
					if err := database.unlinkSceneStudiosTx(ctx, tx, sceneID); err != nil {
						return result, err
					}
					if _, err := database.linkSceneProviderEntityTx(ctx, tx, provider, sceneID, entityID,
						CatalogEntityStudio, 0, now); err != nil {
						return result, err
					}
					if err := database.clearSceneLinkReviewsTx(ctx, tx, provider.ID, sceneID, identity); err != nil {
						return result, err
					}
					existingStudios = []string{entityID}
					returned[CatalogEntityStudio] = append(returned[CatalogEntityStudio], entityID)
					result.linked++
					continue
				}
			}
			if match.entityID == "" || !slices.Contains(existingStudios, match.entityID) {
				// Never overwrite a studio set by hand or by another
				// provider: hold the difference for the operator.
				raised, err := database.recordSceneLinkReviewTx(ctx, tx, provider, libraryID, sceneID,
					MetadataMatchKindStudioConflict, identity, existingStudios, now)
				if err != nil {
					return result, err
				}
				result.count(raised)
				continue
			}
			if _, _, err := database.publishProviderIdentityTx(ctx, tx, libraryID, provider, identity, match, now); err != nil {
				return result, err
			}
			if err := database.clearSceneLinkReviewsTx(ctx, tx, provider.ID, sceneID, identity); err != nil {
				return result, err
			}
			if identified {
				if err := database.adoptSceneLinkTx(ctx, tx, provider.ID, sceneID, match.entityID, now); err != nil {
					return result, err
				}
			}
			returned[CatalogEntityStudio] = append(returned[CatalogEntityStudio], match.entityID)
			continue
		}
		if len(match.ties) > 0 {
			kind := sceneLinkTieKind(identity.kind)
			if kind == "" {
				result.conflicts++
				continue
			}
			raised, err := database.recordSceneLinkReviewTx(ctx, tx, provider, libraryID, sceneID, kind, identity,
				match.ties, now)
			if err != nil {
				return result, err
			}
			result.count(raised)
			continue
		}
		entityID, created, err := database.publishProviderIdentityTx(ctx, tx, libraryID, provider, identity, match, now)
		if err != nil {
			return result, err
		}
		if created {
			result.created++
		}
		if identity.kind != CatalogEntityTag {
			if err := database.clearSceneLinkReviewsTx(ctx, tx, provider.ID, sceneID, identity); err != nil {
				return result, err
			}
		}
		returned[identity.kind] = append(returned[identity.kind], entityID)
		position := nextPosition[identity.kind]
		if identity.kind == CatalogEntityStudio {
			position = 0
		}
		linked, linkErr := database.linkSceneProviderEntityTx(ctx, tx, provider, sceneID, entityID, identity.kind,
			position, now)
		if linkErr != nil {
			return result, linkErr
		}
		if !linked && identified {
			if err := database.adoptSceneLinkTx(ctx, tx, provider.ID, sceneID, entityID, now); err != nil {
				return result, err
			}
		}
		if linked {
			if identity.kind == CatalogEntityStudio {
				existingStudios = []string{entityID}
			} else {
				nextPosition[identity.kind]++
			}
			result.linked++
		}
	}
	for _, kind := range reported {
		if err := database.markSceneLinksReturnedTx(ctx, tx, provider, sceneID, kind, returned[kind]); err != nil {
			return result, err
		}
	}
	return result, nil
}

// unlinkSceneStudiosTx removes a scene's studio links and their sources, for
// a studio that replaces them.
func (database *Database) unlinkSceneStudiosTx(ctx context.Context, tx *sql.Tx, sceneID string) error {
	studios, err := database.sceneRelationshipIDsTx(ctx, tx, sceneID, CatalogEntityStudio)
	if err != nil {
		return err
	}
	for _, studio := range studios {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM scene_entity_relationships WHERE scene_id=?
			AND entity_id=?`), sceneID, studio); err != nil {
			return fmt.Errorf("replace scene studio: %w", err)
		}
		if err := database.forgetSceneLinkSourceTx(ctx, tx, sceneID, studio); err != nil {
			return err
		}
	}
	return nil
}

// sceneLinkDecisions are the operator's decisions on a scene's linking items
// from one provider, by stored key.
type sceneLinkDecisions map[string]string

// sceneLinkDecisionsTx reads, and on PostgreSQL locks, a scene's linking
// items from one provider. The caller holds the library lock first, as every
// linking writer does.
func (database *Database) sceneLinkDecisionsTx(ctx context.Context, tx *sql.Tx, providerID,
	sceneID string) (sceneLinkDecisions, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT external_id,review_status FROM metadata_provider_match_candidates
		WHERE provider_id=? AND entity_id=? AND match_kind<>?`+database.metadataMatchWriteLock()),
		providerID, sceneID, MetadataMatchKindIdentity)
	if err != nil {
		return nil, fmt.Errorf("read scene link decisions: %w", err)
	}
	defer rows.Close()
	decisions := sceneLinkDecisions{}
	for rows.Next() {
		var key, status string
		if err := rows.Scan(&key, &status); err != nil {
			return nil, fmt.Errorf("scan scene link decision: %w", err)
		}
		decisions[key] = status
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene link decisions: %w", err)
	}
	return decisions, nil
}

// refuses reports whether the operator refused this identity on this scene:
// "Don't link" (unmatched) on its tie, or keep on a studio conflict. Either
// holds whatever the identity resolves to later, and a kept conflict holds
// even once the scene has no studio.
func (decisions sceneLinkDecisions) refuses(identity sceneProviderIdentity) bool {
	if identity.kind == CatalogEntityStudio &&
		decisions[sceneLinkReviewKey(MetadataMatchKindStudioConflict, identity.externalID)] == MetadataMatchKeepSeparate {
		return true
	}
	kind := sceneLinkTieKind(identity.kind)
	return kind != "" && decisions[sceneLinkReviewKey(kind, identity.externalID)] == MetadataMatchUnmatched
}

// count records an identity held for Match Review, or skipped because the
// operator already decided it should not link.
func (result *sceneProviderIdentityResult) count(raised bool) {
	if raised {
		result.reviews++
	} else {
		result.conflicts++
	}
}

// lockEntityLibraryIdentitiesTx takes the identity lock of the entity's library before anything
// about the entity is read for a write. An unknown entity takes no lock; the caller's
// own read reports it.
func (database *Database) lockEntityLibraryIdentitiesTx(ctx context.Context, tx *sql.Tx, entityID string) error {
	var libraryID string
	err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM catalog_entities WHERE id = ?`), entityID).Scan(&libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("find entity library: %w", err)
	}
	return database.lockLibraryIdentitiesTx(ctx, tx, libraryID)
}

func (database *Database) lockLibraryIdentitiesTx(ctx context.Context, tx *sql.Tx, libraryID string) error {
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE libraries SET updated_at=updated_at WHERE id=?`),
		libraryID); err != nil {
		return fmt.Errorf("lock scene provider identities: %w", err)
	}
	return nil
}

// sceneHoldsAny reports whether the scene links any of ids.
// heldFirst orders a tie's entities with the ones the scene holds first, so
// the item's capped list (matchKeyLimit) always keeps them: the decision's
// stale check and the operator's choice both need them.
func heldFirst(existing, ids []string) []string {
	ordered := make([]string, 0, len(ids))
	for _, id := range ids {
		if slices.Contains(existing, id) {
			ordered = append(ordered, id)
		}
	}
	for _, id := range ids {
		if !slices.Contains(existing, id) {
			ordered = append(ordered, id)
		}
	}
	return ordered
}

func sceneHoldsAny(existing, ids []string) bool {
	for _, id := range ids {
		if slices.Contains(existing, id) {
			return true
		}
	}
	return false
}

func sceneLinkTieKind(kind CatalogEntityKind) string {
	switch kind {
	case CatalogEntityStudio:
		return MetadataMatchKindStudioTie
	case CatalogEntityPerformer:
		return MetadataMatchKindPerformerTie
	}
	return ""
}

// linkSceneProviderEntityTx adds the link provider's claims named and
// records provider as its source. A studio takes position 0; the caller
// has made sure the scene has no other studio. An existing link, an operator
// removal, or a scene credit correction leaves the relationship as it is.
// A decision an operator makes in Match Review clears a manual removal first.
func (database *Database) linkSceneProviderEntityTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	sceneID, entityID string, kind CatalogEntityKind, position int, now time.Time) (bool, error) {
	removed, err := database.sceneLinkRemovedTx(ctx, tx, sceneID, entityID)
	if err != nil || removed {
		return false, err
	}
	if kind == CatalogEntityPerformer {
		suppressed, err := database.performerSceneSuppressedTx(ctx, tx, provider.LibraryID, sceneID, provider.ID, entityID)
		if err != nil || suppressed {
			return false, err
		}
	}
	linked := true
	if kind == CatalogEntityStudio {
		err = database.insertSceneRelationshipTx(ctx, tx, sceneID, entityID, 0)
	} else {
		linked, err = database.ensureSceneRelationshipTx(ctx, tx, sceneID, entityID, position)
	}
	if err != nil || !linked {
		return false, err
	}
	return true, database.recordSceneLinkProviderTx(ctx, tx, provider.ID, sceneID, entityID, now)
}

// sceneLinkReviewEvidence is a linking item's evidence: the provider's
// identity, as a later decision publishes it the way an apply would, and the
// local entities the item is about.
type sceneLinkReviewEvidence struct {
	Incoming struct {
		Kind       CatalogEntityKind `json:"kind"`
		Namespace  string            `json:"namespace"`
		ExternalID string            `json:"externalId"`
		Name       string            `json:"name"`
		Aliases    []string          `json:"aliases,omitempty"`
		URLs       []string          `json:"urls,omitempty"`
	} `json:"incoming"`
	LocalEntityIDs []string `json:"localEntityIds"`
	// MergedExternalID is, on an entity_merge item, the provider ID that was
	// merged into Incoming.ExternalID upstream.
	MergedExternalID string `json:"mergedExternalId,omitempty"`
	// Confirmed is, on an entity_merge item, whether the provider stated the
	// merge with a redirect marker; otherwise the two entities only claimed
	// the same provider ID.
	Confirmed bool `json:"confirmed,omitempty"`
	Claim     struct {
		Evidence   json.RawMessage `json:"evidence"`
		Confidence float64         `json:"confidence"`
		Authority  int64           `json:"authority"`
		ObservedAt time.Time       `json:"observedAt"`
	} `json:"claim"`
}

func newSceneLinkReviewEvidence(identity sceneProviderIdentity, localIDs []string) sceneLinkReviewEvidence {
	var evidence sceneLinkReviewEvidence
	evidence.Incoming.Kind, evidence.Incoming.Namespace = identity.kind, identity.namespace
	evidence.Incoming.ExternalID, evidence.Incoming.Name = identity.externalID, identity.name
	evidence.Incoming.Aliases, evidence.Incoming.URLs = identity.aliases, identity.urls
	evidence.LocalEntityIDs = append([]string{}, localIDs[:min(len(localIDs), matchKeyLimit)]...)
	evidence.Claim.Evidence = identity.evidence
	if len(evidence.Claim.Evidence) == 0 || len(evidence.Claim.Evidence) > 32<<10 || !json.Valid(evidence.Claim.Evidence) {
		evidence.Claim.Evidence = json.RawMessage(`{}`)
	}
	evidence.Claim.Confidence, evidence.Claim.Authority = identity.confidence, identity.authority
	evidence.Claim.ObservedAt = identity.observedAt
	return evidence
}

func (evidence sceneLinkReviewEvidence) identity() sceneProviderIdentity {
	return sceneProviderIdentity{kind: evidence.Incoming.Kind, namespace: evidence.Incoming.Namespace,
		externalID: evidence.Incoming.ExternalID, name: evidence.Incoming.Name, aliases: evidence.Incoming.Aliases,
		urls: evidence.Incoming.URLs, evidence: evidence.Claim.Evidence, confidence: evidence.Claim.Confidence,
		authority: evidence.Claim.Authority, observedAt: evidence.Claim.ObservedAt}
}

// sceneLinkReviewKey is the stored external_id of a linking item: its kind
// and the provider's ID, so it never collides with the scene's own search
// candidates or another kind's item. An ID too long to fit behind its kind
// is stored as its SHA-256 digest instead; the evidence keeps the whole ID,
// and the API shows that.
func sceneLinkReviewKey(kind, externalID string) string {
	if key := kind + ":" + externalID; len(key) <= 191 {
		return key
	}
	digest := sha256.Sum256([]byte(externalID))
	return kind + ":sha256:" + hex.EncodeToString(digest[:])
}

// recordSceneLinkReviewTx holds a provider identity for Match Review on a
// scene. It reports false when the operator's remembered decision already
// answers it: keep for a studio conflict, unmatched for a tie.
func (database *Database) recordSceneLinkReviewTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider,
	libraryID, sceneID, kind string, identity sceneProviderIdentity, localIDs []string, now time.Time) (bool, error) {
	key := sceneLinkReviewKey(kind, identity.externalID)
	if err := database.retireSceneLinkReviewsTx(ctx, tx, provider.ID, sceneID, identity, kind); err != nil {
		return false, err
	}
	encoded, err := json.Marshal(newSceneLinkReviewEvidence(identity, localIDs))
	if err != nil {
		return false, fmt.Errorf("encode scene link review: %w", err)
	}
	var id, status string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT id,review_status FROM metadata_provider_match_candidates
		WHERE provider_id=? AND entity_id=? AND external_id=?`+database.metadataMatchWriteLock()),
		provider.ID, sceneID, key).Scan(&id, &status)
	if errors.Is(err, sql.ErrNoRows) {
		id, err = newUUIDv7()
		if err != nil {
			return false, err
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_match_candidates
			(id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,review_status,
			available,reviewed_by,observed_at,reviewed_at,updated_at,match_kind) VALUES (?,?,?,?,'scene',?,?,?,?,?,'',?,NULL,?,?)`),
			id, provider.ID, libraryID, sceneID, key, identity.name, string(encoded), MetadataMatchPending, true,
			formatTime(now), formatTime(now), kind); err != nil {
			return false, fmt.Errorf("record scene link review: %w", err)
		}
		return true, nil
	}
	if err != nil {
		return false, fmt.Errorf("find scene link review: %w", err)
	}
	remembered := (kind == MetadataMatchKindStudioConflict && status == MetadataMatchKeepSeparate) ||
		(kind != MetadataMatchKindStudioConflict && status == MetadataMatchUnmatched)
	if !remembered {
		status = MetadataMatchPending
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET display_name=?,
		evidence_json=?,review_status=?,available=?,observed_at=?,updated_at=? WHERE id=?`), identity.name,
		string(encoded), status, true, formatTime(now), formatTime(now), id); err != nil {
		return false, fmt.Errorf("refresh scene link review: %w", err)
	}
	return !remembered, nil
}

// clearSceneLinkReviewsTx removes a scene's pending linking items for an
// identity that has since linked without review. A decided item stays.
func (database *Database) clearSceneLinkReviewsTx(ctx context.Context, tx *sql.Tx, providerID, sceneID string,
	identity sceneProviderIdentity) error {
	return database.retireSceneLinkReviewsTx(ctx, tx, providerID, sceneID, identity, "")
}

// retireSceneLinkReviewsTx removes a scene's pending linking items for an
// identity, except one of kind keep: a studio that was a tie and is now a
// conflict, or the reverse, leaves no stale pending item. A decided item
// stays.
func (database *Database) retireSceneLinkReviewsTx(ctx context.Context, tx *sql.Tx, providerID, sceneID string,
	identity sceneProviderIdentity, keep string) error {
	kinds := []string{MetadataMatchKindPerformerTie}
	if identity.kind == CatalogEntityStudio {
		kinds = []string{MetadataMatchKindStudioConflict, MetadataMatchKindStudioTie}
	}
	for _, kind := range kinds {
		if kind == keep {
			continue
		}
		key := sceneLinkReviewKey(kind, identity.externalID)
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_match_candidates
			WHERE provider_id=? AND entity_id=? AND external_id=? AND review_status=?`), providerID, sceneID, key,
			MetadataMatchPending); err != nil {
			return fmt.Errorf("clear scene link review: %w", err)
		}
	}
	return nil
}

func decodeSceneLinkReviewEvidence(item MetadataMatchCandidate) (sceneLinkReviewEvidence, error) {
	var evidence sceneLinkReviewEvidence
	if err := json.Unmarshal(item.EvidenceJSON, &evidence); err != nil || evidence.Incoming.ExternalID == "" {
		return sceneLinkReviewEvidence{}, ErrMetadataClaimInvalid
	}
	return evidence, nil
}

// describeSceneLinkReview fills a linking item's local entities and the
// entity that now holds the provider's identity.
func (database *Database) describeSceneLinkReview(ctx context.Context, item *MetadataMatchCandidate) error {
	evidence, err := decodeSceneLinkReviewEvidence(*item)
	if err != nil {
		return nil
	}
	item.ExternalID = evidence.Incoming.ExternalID
	item.LocalEntities = []MetadataMatchLocalEntity{}
	localIDs := evidence.LocalEntityIDs
	if item.Kind == MetadataMatchKindStudioConflict {
		// A conflict is about the scene's studio as it is now, which an
		// operator may have changed since the item was recorded.
		sceneID, err := database.canonicalSceneID(ctx, item.EntityID)
		if err != nil {
			return err
		}
		if localIDs, err = database.sceneStudioIDs(ctx, database.sql, sceneID); err != nil {
			return err
		}
	}
	// A scene item shows where the scene's own links to these entities came
	// from; Match Review is administrator-only.
	var sources map[string]SceneLinkSource
	if item.EntityKind == "scene" {
		sceneID, err := database.canonicalSceneID(ctx, item.EntityID)
		if err != nil {
			return err
		}
		if sources, err = database.ListSceneLinkSources(ctx, sceneID, evidence.Incoming.Kind); err != nil {
			return err
		}
	}
	for _, id := range localIDs {
		var entity MetadataMatchLocalEntity
		err := database.sql.QueryRowContext(ctx, database.bind(`SELECT e.id,e.kind,e.name,
			(SELECT COUNT(*) FROM scene_entity_relationships r WHERE r.entity_id=e.id)
			FROM catalog_entities e WHERE e.id=? AND e.library_id=?`), id, item.LibraryID).Scan(&entity.ID,
			&entity.Kind, &entity.Name, &entity.SceneCount)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return fmt.Errorf("describe scene link review: %w", err)
		}
		if source, linked := sources[entity.ID]; linked {
			entity.LinkSource = &source
		}
		item.LocalEntities = append(item.LocalEntities, entity)
	}
	err = database.sql.QueryRowContext(ctx, database.bind(`SELECT entity_id FROM catalog_entity_aliases
		WHERE library_id=? AND namespace=? AND external_id=?`), item.LibraryID, evidence.Incoming.Namespace,
		evidence.Incoming.ExternalID).Scan(&item.MatchedEntityID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("find scene link review owner: %w", err)
	}
	return nil
}

// sceneStudioIDs lists a scene's studios, sorted.
func (database *Database) sceneStudioIDs(ctx context.Context, querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
}, sceneID string) ([]string, error) {
	rows, err := querier.QueryContext(ctx, database.bind(`SELECT relationship.entity_id FROM scene_entity_relationships relationship
		JOIN catalog_entities entity ON entity.id=relationship.entity_id
		WHERE relationship.scene_id=? AND entity.kind=? ORDER BY relationship.entity_id`), sceneID, CatalogEntityStudio)
	if err != nil {
		return nil, fmt.Errorf("list scene studios: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan scene studio: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene studios: %w", err)
	}
	return ids, nil
}

// errSceneLinkStale is decideSceneLinkReviewTx's signal that it refreshed a
// stale item; the caller commits the refresh and reports
// ErrMetadataMatchStale.
var errSceneLinkStale = errors.New("scene link review refreshed")

func (database *Database) metadataProviderTx(ctx context.Context, tx *sql.Tx, id string) (MetadataProvider, error) {
	return database.scanMetadataProvider(tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), id))
}

// decideSceneLinkReviewTx applies an operator's decision on a linking item
// and returns the status it stores.
//
//	studio_conflict  replace        link the provider's studio in place of the
//	                                scene's, creating or aliasing it as an
//	                                apply does (stored matched)
//	                 keep           keep the scene's studio; the provider's
//	                                same studio is not raised again (stored
//	                                keep_separate)
//	studio_tie,      matched +      alias that local entity and link it
//	performer_tie    entityId
//	                 keep_separate  none of them: create the provider's own
//	                                entity and link it
//	                 unmatched      link nothing; not raised again
//
// A matched tie decision also settles another scene's pending tie for the
// same identity when that tie offered the chosen entity and the scene can take
// it (compatibleSceneLinkReviewsTx); every other tie stays pending.
func (database *Database) decideSceneLinkReviewTx(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate,
	decision, entityID, actor string) (string, error) {
	evidence, err := decodeSceneLinkReviewEvidence(item)
	if err != nil {
		return "", err
	}
	identity := evidence.identity()
	provider, err := database.metadataProviderTx(ctx, tx, item.ProviderID)
	if err != nil {
		return "", err
	}
	// DecideMetadataMatchCandidate already holds the library's identity lock.
	sceneID, err := database.canonicalSceneIDTx(ctx, tx, item.EntityID)
	if err != nil {
		return "", err
	}
	status, target := "", ""
	switch item.Kind {
	case MetadataMatchKindEntityMerge:
		if status, target, err = database.decideEntityMergeReviewTx(ctx, tx, provider, item, evidence, decision,
			entityID); err != nil {
			return "", err
		}
	case MetadataMatchKindStudioConflict:
		if entityID != "" {
			return "", ErrMetadataClaimInvalid
		}
		switch decision {
		case MetadataMatchKeep:
			status = MetadataMatchKeepSeparate
		case MetadataMatchReplace:
			status = MetadataMatchMatched
			current, err := database.sceneStudioIDs(ctx, tx, sceneID)
			if err != nil {
				return "", err
			}
			recorded := slices.Sorted(slices.Values(evidence.LocalEntityIDs))
			if !slices.Equal(current, recorded) {
				// The scene's studio changed since the item was recorded:
				// the operator decided against a studio it no longer has.
				evidence.LocalEntityIDs = current
				encoded, err := json.Marshal(evidence)
				if err != nil {
					return "", fmt.Errorf("encode scene link review: %w", err)
				}
				if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates
					SET evidence_json=?,updated_at=? WHERE id=?`), string(encoded), formatTime(time.Now().UTC()),
					item.ID); err != nil {
					return "", fmt.Errorf("refresh scene link review: %w", err)
				}
				return "", errSceneLinkStale
			}
			match, err := database.matchProviderIdentityTx(ctx, tx, item.LibraryID, provider, identity)
			if err != nil {
				return "", err
			}
			if match.wrongKind {
				return "", ErrMetadataClaimInvalid
			}
			if len(match.ties) > 0 {
				return "", ErrMetadataMatchAmbiguous
			}
			if target, _, err = database.publishProviderIdentityTx(ctx, tx, item.LibraryID, provider, identity, match, time.Now().UTC()); err != nil {
				return "", err
			}
			if err := database.replaceSceneStudioByHandTx(ctx, tx, sceneID, target, current, time.Now().UTC()); err != nil {
				return "", err
			}
		default:
			return "", ErrMetadataClaimInvalid
		}
	case MetadataMatchKindStudioTie, MetadataMatchKindPerformerTie:
		if item.Kind == MetadataMatchKindStudioTie &&
			(decision == MetadataMatchMatched || decision == MetadataMatchKeepSeparate) {
			// The deciding scene may hold only studios the tie offered; one
			// set since that the tie never offered makes the decision
			// stale, and nothing is published or closed.
			current, err := database.sceneStudioIDs(ctx, tx, sceneID)
			if err != nil {
				return "", err
			}
			for _, studio := range current {
				if !slices.Contains(evidence.LocalEntityIDs, studio) {
					return "", ErrMetadataMatchStale
				}
			}
		}
		switch decision {
		case MetadataMatchMatched:
			if entityID == "" || !slices.Contains(evidence.LocalEntityIDs, entityID) {
				return "", ErrMetadataClaimInvalid
			}
			entity, err := database.getCatalogEntityTx(ctx, tx, entityID)
			if errors.Is(err, ErrCatalogEntityNotFound) {
				return "", ErrMetadataClaimInvalid
			}
			if err != nil {
				return "", err
			}
			if entity.Kind != identity.kind || entity.LibraryID != item.LibraryID {
				return "", ErrMetadataClaimInvalid
			}
			owner, err := database.catalogAliasOwnerTx(ctx, tx, item.LibraryID, identity.namespace, identity.externalID)
			if err != nil {
				return "", err
			}
			if owner != "" && owner != entityID {
				return "", ErrMetadataMatchOwned
			}
			// A person may have been linked or rejected since this tie was recorded.
			if owner == "" && identity.isTMDBCastPerson(provider) {
				conflicts, err := database.conflictingTMDBCastTx(ctx, tx, item.LibraryID, []string{entityID}, identity.externalID)
				if err != nil {
					return "", err
				}
				if len(conflicts) > 0 {
					return "", ErrMetadataMatchStale
				}
			}
			target, status = entityID, MetadataMatchMatched
			if _, _, err := database.publishProviderIdentityTx(ctx, tx, item.LibraryID, provider, identity,
				providerIdentityMatch{entityID: entityID, aliased: owner != ""}, time.Now().UTC()); err != nil {
				return "", err
			}
		case MetadataMatchKeepSeparate:
			if entityID != "" {
				return "", ErrMetadataClaimInvalid
			}
			owner, err := database.catalogAliasOwnerTx(ctx, tx, item.LibraryID, identity.namespace, identity.externalID)
			if err != nil {
				return "", err
			}
			if owner != "" {
				// The id may have reached another entity since the tie was
				// recorded; reuse it only when it is of the tie's kind.
				ownerEntity, err := database.getCatalogEntityTx(ctx, tx, owner)
				if err != nil {
					return "", err
				}
				if ownerEntity.Kind != identity.kind {
					return "", ErrMetadataMatchOwned
				}
			}
			match := providerIdentityMatch{entityID: owner, aliased: owner != ""}
			if target, _, err = database.publishProviderIdentityTx(ctx, tx, item.LibraryID, provider, identity, match,
				time.Now().UTC()); err != nil {
				return "", err
			}
			status = MetadataMatchKeepSeparate
		case MetadataMatchUnmatched:
			if entityID != "" {
				return "", ErrMetadataClaimInvalid
			}
			status = MetadataMatchUnmatched
		default:
			return "", ErrMetadataClaimInvalid
		}
	default:
		return "", ErrMetadataClaimInvalid
	}
	now := time.Now().UTC()
	settled := []MetadataMatchCandidate{item}
	tie := item.Kind == MetadataMatchKindStudioTie || item.Kind == MetadataMatchKindPerformerTie
	if target != "" && item.Kind == MetadataMatchKindStudioTie {
		current, err := database.sceneStudioIDs(ctx, tx, sceneID)
		if err != nil {
			return "", err
		}
		if err := database.replaceSceneStudioByHandTx(ctx, tx, sceneID, target, current, now); err != nil {
			return "", err
		}
	} else if target != "" && tie {
		position, err := database.nextSceneRelationshipPositionTx(ctx, tx, sceneID, identity.kind)
		if err != nil {
			return "", err
		}
		if err := database.addSceneLinkByHandTx(ctx, tx, sceneID, target, position, now); err != nil {
			return "", err
		}
	}
	if target != "" && decision == MetadataMatchMatched && tie {
		others, err := database.compatibleSceneLinkReviewsTx(ctx, tx, item, target)
		if err != nil {
			return "", err
		}
		for _, other := range others {
			if err := database.linkSceneTieTx(ctx, tx, provider, other.sceneID, target, identity.kind); err != nil {
				return "", err
			}
			settled = append(settled, other.item)
		}
	}
	for _, review := range settled {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET review_status=?,
			reviewed_by=?,reviewed_at=?,updated_at=? WHERE id=?`), status, actor, formatTime(now), formatTime(now),
			review.ID); err != nil {
			return "", fmt.Errorf("review scene link: %w", err)
		}
		if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: review.ProviderID,
			LibraryID: review.LibraryID, EntityID: review.EntityID, Action: "match_reviewed", Actor: actor,
			DetailJSON: mustMetadataJSON(map[string]any{"candidateId": review.ID, "externalId": identity.externalID,
				"kind": review.Kind, "decision": decision, "entityId": target}), OccurredAt: now}); err != nil {
			return "", err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata",
		json.RawMessage(`{"operation":"metadata_match_reviewed"}`)); err != nil {
		return "", err
	}
	if target != "" {
		if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.relationships",
			json.RawMessage(`{"operation":"provider_identity_reconciled"}`)); err != nil {
			return "", err
		}
	}
	return status, nil
}

// moveSceneLinkReviewsTx moves a combined scene's linking items, pending and
// decided, to its canonical scene. When both scenes hold an item for the same
// provider identity and kind, a decided item wins over a pending one, and the
// canonical scene's wins between two of the same standing.
func (database *Database) moveSceneLinkReviewsTx(ctx context.Context, tx *sql.Tx, source, canonical string) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT s.id,s.review_status,c.id,c.review_status
		FROM metadata_provider_match_candidates s JOIN metadata_provider_match_candidates c
			ON c.provider_id=s.provider_id AND c.external_id=s.external_id AND c.entity_id=?
		WHERE s.entity_id=? AND s.match_kind<>?`), canonical, source, MetadataMatchKindIdentity)
	if err != nil {
		return fmt.Errorf("list combined scene link reviews: %w", err)
	}
	drop := []string{}
	for rows.Next() {
		var sourceID, sourceStatus, canonicalID, canonicalStatus string
		if err := rows.Scan(&sourceID, &sourceStatus, &canonicalID, &canonicalStatus); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan combined scene link review: %w", err)
		}
		if canonicalStatus == MetadataMatchPending && sourceStatus != MetadataMatchPending {
			drop = append(drop, canonicalID)
		} else {
			drop = append(drop, sourceID)
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("iterate combined scene link reviews: %w", err)
	}
	_ = rows.Close()
	for _, id := range drop {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_match_candidates WHERE id=?`), id); err != nil {
			return fmt.Errorf("drop duplicate scene link review: %w", err)
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_match_candidates SET entity_id=?
		WHERE entity_id=? AND match_kind<>?`), canonical, source, MetadataMatchKindIdentity); err != nil {
		return fmt.Errorf("move scene link reviews to the canonical scene: %w", err)
	}
	return nil
}

// compatibleSceneLinkReview is another scene's pending tie that a decision
// settles too.
type compatibleSceneLinkReview struct {
	item    MetadataMatchCandidate
	sceneID string
}

// compatibleSceneLinkReviewsTx lists the other scenes' pending ties for the
// same provider identity that a matched decision on target also answers: the
// tie offered target, and the scene can take it (a studio only when the scene
// has no studio or already has target). Any other tie stays pending.
func (database *Database) compatibleSceneLinkReviewsTx(ctx context.Context, tx *sql.Tx, item MetadataMatchCandidate,
	target string) ([]compatibleSceneLinkReview, error) {
	pending, err := database.pendingSceneLinkReviewsTx(ctx, tx, item)
	if err != nil {
		return nil, err
	}
	compatible := []compatibleSceneLinkReview{}
	for _, other := range pending {
		evidence, err := decodeSceneLinkReviewEvidence(other)
		if err != nil || !slices.Contains(evidence.LocalEntityIDs, target) {
			continue
		}
		sceneID, err := database.canonicalSceneIDTx(ctx, tx, other.EntityID)
		if err != nil {
			return nil, err
		}
		if item.Kind == MetadataMatchKindStudioTie {
			studios, err := database.sceneStudioIDs(ctx, tx, sceneID)
			if err != nil {
				return nil, err
			}
			if len(studios) > 0 && !slices.Contains(studios, target) {
				continue
			}
		}
		compatible = append(compatible, compatibleSceneLinkReview{item: other, sceneID: sceneID})
	}
	return compatible, nil
}

// pendingSceneLinkReviewsTx lists the other scenes' pending items for the
// same provider identity and kind.
func (database *Database) pendingSceneLinkReviewsTx(ctx context.Context, tx *sql.Tx,
	item MetadataMatchCandidate) ([]MetadataMatchCandidate, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT `+metadataMatchColumns+` FROM metadata_provider_match_candidates
		WHERE provider_id=? AND match_kind=? AND external_id=? AND review_status=? AND id<>? ORDER BY id`),
		item.ProviderID, item.Kind, item.key, MetadataMatchPending, item.ID)
	if err != nil {
		return nil, fmt.Errorf("list pending scene link reviews: %w", err)
	}
	defer rows.Close()
	items := []MetadataMatchCandidate{}
	for rows.Next() {
		var other MetadataMatchCandidate
		if err := scanMetadataMatchCandidate(rows, &other); err != nil {
			return nil, err
		}
		items = append(items, other)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate pending scene link reviews: %w", err)
	}
	return items, nil
}

// linkSceneTieTx links a resolved tie's entity to a scene. A scene that has
// gained another studio since keeps it.
func (database *Database) linkSceneTieTx(ctx context.Context, tx *sql.Tx, provider MetadataProvider, sceneID,
	entityID string, kind CatalogEntityKind) error {
	now := time.Now().UTC()
	if kind == CatalogEntityStudio {
		studios, err := database.sceneRelationshipIDsTx(ctx, tx, sceneID, CatalogEntityStudio)
		if err != nil || len(studios) > 0 {
			return err
		}
		_, err = database.linkSceneProviderEntityTx(ctx, tx, provider, sceneID, entityID, kind, 0, now)
		return err
	}
	position, err := database.nextSceneRelationshipPositionTx(ctx, tx, sceneID, kind)
	if err != nil {
		return err
	}
	_, err = database.linkSceneProviderEntityTx(ctx, tx, provider, sceneID, entityID, kind, position, now)
	return err
}
