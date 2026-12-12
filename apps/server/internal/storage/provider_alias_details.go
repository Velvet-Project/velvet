package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strings"
	"time"
)

// Provider ID details. An entity or scene keeps every provider ID
// it was ever matched by, so later lookups still find it: the live record,
// records the provider deleted and merged into it, and older IDs the live
// record reports as merged into it. CatalogEntityAliasDetails and
// SceneAliasDetails say which is which, from the claims alone
// (relational_metadata_claims for an entity, scene_provider_metadata_claims
// for a scene):
//
//   - each claim belongs to the provider record whose ID its evidence names
//     as externalId, at the top level (Core's own evidence) or under the
//     sourceEvidence Core wraps a plugin's evidence in, the top level winning.
//     A claim whose evidence names no ID belongs to the provider's only ID on
//     the entity, if it has exactly one;
//   - a record's state is read from all its claims observed at its latest
//     observation instant: a mergedIntoId naming another ID makes it merged,
//     deleted makes it deleted, and otherwise it is current. Its name (title
//     for a scene) and disambiguation are those of its latest such claim,
//     even when that claim is empty;
//   - a current record's external_alias claims list the IDs merged into it.
//     A current or deleted record that a current record lists is merged into
//     that one, unless the two list each other through a cycle of current
//     records of any length: Core cannot order such merges, so the records
//     of the cycle stay current. An ID with no claims of its own that a
//     current record lists is unknown, merged into that record; an ID with no
//     claims that nothing lists is unknown with no target.
//
// SQL selects, per record, only the claims these rules read: every claim at
// the record's latest instant, the latest name and disambiguation, and each
// distinct external_alias value. Records are budgeted, most recently seen
// first; a record past the budget is left undescribed and the answer says it
// is incomplete. Nothing is stored: the details are derived on each read.

// ProviderAliasStatus says what a provider ID on an entity is.
type ProviderAliasStatus string

const (
	// ProviderAliasCurrent is a record claims are read from now.
	ProviderAliasCurrent ProviderAliasStatus = "current"
	// ProviderAliasMerged is a record the provider merged into another.
	ProviderAliasMerged ProviderAliasStatus = "merged"
	// ProviderAliasDeleted is a record the provider deleted with no merge target.
	ProviderAliasDeleted ProviderAliasStatus = "deleted"
	// ProviderAliasUnknown is an ID with no claims of its own.
	ProviderAliasUnknown ProviderAliasStatus = "unknown"
)

var providerAliasStatusRank = map[ProviderAliasStatus]int{ProviderAliasCurrent: 0, ProviderAliasMerged: 1,
	ProviderAliasDeleted: 2, ProviderAliasUnknown: 3}

// ProviderAliasDetail is one external alias with what the provider record
// behind it is.
type ProviderAliasDetail struct {
	Namespace  string
	ExternalID string
	Status     ProviderAliasStatus
	// MergedIntoExternalID is the record a merged ID was merged into, or the
	// current record that lists an unknown ID; empty otherwise.
	MergedIntoExternalID string
	// Name and Disambiguation are the record's own, from its latest claims;
	// empty when it has none or the latest is empty.
	Name           string
	Disambiguation string
	// LastSeenAt is the most recent observation of a claim from the record;
	// nil when it has none.
	LastSeenAt *time.Time
	// URL is the record's page at the provider, when the provider has record
	// pages (capability RecordPages); empty otherwise.
	URL string
	// ImageID is an image already imported from this provider record for the
	// entity, or empty. See providerAliasImages.
	ImageID string
}

// ProviderAliasDetails is every external alias of an entity or scene, the
// same set its aliases list, ordered current, merged, deleted, unknown, then
// by namespace and ID. Incomplete is true when more provider records have
// claims than the budget describes: the IDs of the records left out read as
// unknown.
type ProviderAliasDetails struct {
	Items      []ProviderAliasDetail
	Incomplete bool
}

// providerAliasRecordBudget bounds the provider records one answer
// describes, most recently seen first.
var providerAliasRecordBudget = 500

type providerAliasKey struct{ provider, externalID string }

type providerAliasState struct {
	deleted    bool
	mergedInto string
}

type providerAliasRecord struct {
	lastSeen         time.Time
	states           []providerAliasState
	name             string
	nameSeen         time.Time
	named            bool
	disambiguation   string
	disambiguationAt time.Time
	labeled          bool
	lists            []string
	order            int
}

type providerAliasSource struct {
	kind      string
	libraryID string
	aliases   []CatalogEntityAlias
	// claims selects id, field_name, value_json, provider (the key),
	// evidence_json and observed_at of the claims to read.
	claims     string
	claimsArgs []any
}

type providerEvidenceMarker struct {
	Deleted      *bool  `json:"deleted"`
	MergedIntoID string `json:"mergedIntoId"`
}

// providerClaimState reads a record's state from one claim's evidence.
// Core's top-level fields win over the plugin's own.
func providerClaimState(evidence string) providerAliasState {
	var decoded struct {
		providerEvidenceMarker
		SourceEvidence json.RawMessage `json:"sourceEvidence"`
	}
	if json.Unmarshal([]byte(evidence), &decoded) != nil {
		return providerAliasState{}
	}
	marker := decoded.providerEvidenceMarker
	var source providerEvidenceMarker
	if len(decoded.SourceEvidence) > 0 && json.Unmarshal(decoded.SourceEvidence, &source) == nil {
		if marker.Deleted == nil {
			marker.Deleted = source.Deleted
		}
		if strings.TrimSpace(marker.MergedIntoID) == "" {
			marker.MergedIntoID = source.MergedIntoID
		}
	}
	return providerAliasState{deleted: marker.Deleted != nil && *marker.Deleted,
		mergedInto: strings.TrimSpace(marker.MergedIntoID)}
}

// CatalogEntityAliasDetails describes the entity's external aliases.
func (database *Database) CatalogEntityAliasDetails(ctx context.Context, entityID string) (ProviderAliasDetails, error) {
	entity, err := database.getCatalogEntity(ctx, entityID)
	if err != nil {
		return ProviderAliasDetails{}, err
	}
	aliases, err := database.listCatalogEntityAliases(ctx, entity.ID)
	if err != nil {
		return ProviderAliasDetails{}, err
	}
	details, err := database.describeProviderAliases(ctx, providerAliasSource{kind: string(entity.Kind),
		libraryID: entity.LibraryID, aliases: aliases,
		claims: `SELECT id, field_name, value_json, provider, evidence_json, observed_at
			FROM relational_metadata_claims WHERE entity_id = ?`, claimsArgs: []any{entity.ID}})
	if err != nil || len(details.Items) == 0 {
		return details, err
	}
	images, err := database.providerAliasImages(ctx, entity.LibraryID, entity.ID)
	if err != nil {
		return ProviderAliasDetails{}, err
	}
	for index := range details.Items {
		detail := &details.Items[index]
		detail.ImageID = images[providerAliasKey{provider: detail.Namespace, externalID: detail.ExternalID}]
	}
	return details, nil
}

// providerAliasImages picks, per provider ID of a catalog entity, one image
// already imported from that provider record: an image whose relationship
// evidence names the ID for this entity, while the provider's ownership of
// that relationship is active (the rule provider portrait candidates use). A
// performer's gallery can name co-performers too, so an image naming fewer
// entities wins (a solo portrait over a group photo), then the most recently
// updated, then the image ID. It reads only what imports stored; nothing is
// fetched from the provider. Scene images carry no such evidence yet.
func (database *Database) providerAliasImages(ctx context.Context, libraryID, entityID string) (map[providerAliasKey]string, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT e.namespace, e.external_id, i.id
		FROM catalog_relationship_evidence e
		JOIN catalog_images i ON i.id=e.target_id AND e.target_kind='image'
		JOIN metadata_providers p ON p.library_id=i.library_id AND p.provider_key=e.namespace
		JOIN metadata_provider_relationship_ownership o ON o.provider_id=p.id AND o.target_kind='image'
			AND o.target_id=i.id AND o.entity_id=e.resolved_entity_id
		WHERE i.library_id=? AND e.resolved_entity_id=? AND o.active=?
		ORDER BY (SELECT COUNT(DISTINCT shared.resolved_entity_id) FROM catalog_relationship_evidence shared
			WHERE shared.target_kind='image' AND shared.target_id=i.id), i.updated_at DESC, i.id`),
		libraryID, entityID, true)
	if err != nil {
		return nil, fmt.Errorf("list provider alias images: %w", err)
	}
	defer rows.Close()
	images := map[providerAliasKey]string{}
	for rows.Next() {
		var namespace, externalID, imageID string
		if err := rows.Scan(&namespace, &externalID, &imageID); err != nil {
			return nil, fmt.Errorf("scan provider alias image: %w", err)
		}
		key := providerAliasKey{provider: namespace, externalID: externalID}
		if _, chosen := images[key]; !chosen {
			images[key] = imageID
		}
	}
	return images, rows.Err()
}

// SceneAliasDetails describes the scene's external aliases.
func (database *Database) SceneAliasDetails(ctx context.Context, sceneID string) (ProviderAliasDetails, error) {
	var libraryID string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), sceneID).
		Scan(&libraryID)
	if errors.Is(err, sql.ErrNoRows) {
		return ProviderAliasDetails{}, ErrSceneNotFound
	}
	if err != nil {
		return ProviderAliasDetails{}, fmt.Errorf("find scene for provider alias details: %w", err)
	}
	// Every alias the scene's alias list returns, so a late-sorting current
	// ID is never left out.
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT namespace, external_id FROM scene_external_aliases
		WHERE scene_id = ? ORDER BY namespace, external_id`), sceneID)
	if err != nil {
		return ProviderAliasDetails{}, fmt.Errorf("list scene aliases for details: %w", err)
	}
	defer rows.Close()
	aliases := []CatalogEntityAlias{}
	for rows.Next() {
		var alias CatalogEntityAlias
		if err := rows.Scan(&alias.Namespace, &alias.ExternalID); err != nil {
			return ProviderAliasDetails{}, fmt.Errorf("scan scene alias for details: %w", err)
		}
		aliases = append(aliases, alias)
	}
	if err := rows.Err(); err != nil {
		return ProviderAliasDetails{}, fmt.Errorf("iterate scene aliases for details: %w", err)
	}
	return database.describeProviderAliases(ctx, providerAliasSource{kind: "scene", libraryID: libraryID,
		aliases: aliases, claims: `SELECT claim.id, claim.field_name, claim.value_json, provider.provider_key AS provider,
			claim.evidence_json, claim.observed_at FROM scene_provider_metadata_claims claim
			JOIN metadata_providers provider ON provider.id = claim.provider_id WHERE claim.scene_id = ?`,
		claimsArgs: []any{sceneID}})
}

// evidenceDocumentSQL is column's evidence as a JSON document, or NULL when
// it does not parse. The cast goes through velvet_try_jsonb
// (migrationEvidenceJSONHelper): text that is valid JSON can still fail the
// jsonb cast (a \u0000 escape), and one such row must never fail the read.
func (database *Database) evidenceDocumentSQL(column string) string {
	return `velvet_try_jsonb(` + column + `)`
}

// evidenceDocumentBarrierSQL keeps Postgres from flattening the subquery that
// computes evidence_doc into each of its uses, which would call
// velvet_try_jsonb once per reference (three times per claim) instead of once.
func (database *Database) evidenceDocumentBarrierSQL() string {
	return ` OFFSET 0`
}

// evidenceExternalIDSQL is the text of the string externalId in the evidence
// document doc (evidenceDocumentSQL), at the top level or else under
// sourceEvidence, or empty. A document that is not a JSON object, or none,
// names no record.
func (database *Database) evidenceExternalIDSQL(doc string) string {
	return `(CASE WHEN jsonb_typeof(` + doc + `)='object' THEN COALESCE(
		CASE WHEN jsonb_typeof(` + doc + `->'externalId')='string'
			THEN NULLIF(TRIM(` + doc + `->>'externalId'),'') END,
		CASE WHEN jsonb_typeof(` + doc + `->'sourceEvidence'->'externalId')='string'
			THEN NULLIF(TRIM(` + doc + `->'sourceEvidence'->>'externalId'),'') END,
		'') ELSE '' END)`
}

// providerAliasClaimsSQL ranks the claims base selects by provider record
// and keeps only those the rules read, for the budgeted records.
func (database *Database) providerAliasClaimsSQL(base string) string {
	return `SELECT field_name, value_json, provider, evidence_json, observed_at, record_id, record_order,
		state_rank FROM (
		SELECT field_name, provider, observed_at, record_id, state_rank, field_rank, value_rank,
			CASE WHEN field_name IN ('name','title','disambiguation','external_alias') THEN value_json ELSE '' END
				AS value_json,
			CASE WHEN state_rank = 1 THEN evidence_json ELSE '' END AS evidence_json,
			DENSE_RANK() OVER (ORDER BY record_seen DESC, provider, record_id) AS record_order
		FROM (
			SELECT id, field_name, value_json, provider, evidence_json, observed_at, record_id,
				MAX(observed_key) OVER (PARTITION BY provider, record_id) AS record_seen,
				RANK() OVER (PARTITION BY provider, record_id ORDER BY observed_key DESC) AS state_rank,
				ROW_NUMBER() OVER (PARTITION BY provider, record_id, field_name
					ORDER BY observed_key DESC, id DESC) AS field_rank,
				ROW_NUMBER() OVER (PARTITION BY provider, record_id, field_name, value_json
					ORDER BY observed_key DESC, id DESC) AS value_rank
			FROM (SELECT id, field_name, value_json, provider, evidence_json, observed_at,
				` + observedOrderSQL("observed_at") + ` AS observed_key,
				` + database.evidenceExternalIDSQL("evidence_doc") + ` AS record_id
				FROM (SELECT id, field_name, value_json, provider, evidence_json, observed_at,
					` + database.evidenceDocumentSQL("evidence_json") + ` AS evidence_doc
					FROM (` + base + `) base_claims` + database.evidenceDocumentBarrierSQL() + `) claims) keyed
		) ranked
	) kept WHERE record_order <= ? AND (state_rank = 1
		OR (field_name IN ('name','title','disambiguation') AND field_rank = 1)
		OR (field_name = 'external_alias' AND value_rank = 1))
	ORDER BY record_order, field_name`
}

func (database *Database) describeProviderAliases(ctx context.Context, source providerAliasSource) (ProviderAliasDetails, error) {
	if len(source.aliases) == 0 {
		return ProviderAliasDetails{Items: []ProviderAliasDetail{}}, nil
	}
	providers, err := database.ListMetadataProviders(ctx, source.libraryID)
	if err != nil {
		return ProviderAliasDetails{}, err
	}
	// An alias belongs to the provider whose key or stash-box endpoint
	// namespace it is under; an alias under no configured provider's
	// namespace is matched to claims of the provider named like it.
	providerByKey := map[string]MetadataProvider{}
	namespaceProvider := map[string]string{}
	for _, provider := range providers {
		providerByKey[provider.Key] = provider
		namespaceProvider[provider.Key] = provider.Key
		if provider.claimAdapter() == MetadataProviderAdapterStashBox {
			if namespace := StashBoxEndpointNamespace(provider.Endpoint, source.kind); namespace != "" {
				namespaceProvider[namespace] = provider.Key
			}
		}
	}
	aliasProvider := func(alias CatalogEntityAlias) string {
		if key, found := namespaceProvider[alias.Namespace]; found {
			return key
		}
		return alias.Namespace
	}
	providerIDs := map[string]map[string]bool{}
	for _, alias := range source.aliases {
		key := aliasProvider(alias)
		if providerIDs[key] == nil {
			providerIDs[key] = map[string]bool{}
		}
		providerIDs[key][alias.ExternalID] = true
	}

	arguments := append(append([]any(nil), source.claimsArgs...), providerAliasRecordBudget+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(database.providerAliasClaimsSQL(source.claims)),
		arguments...)
	if err != nil {
		return ProviderAliasDetails{}, fmt.Errorf("list provider alias claims: %w", err)
	}
	defer rows.Close()
	result := ProviderAliasDetails{}
	records := map[providerAliasKey]*providerAliasRecord{}
	for rows.Next() {
		var field, value, provider, evidence, observed, recordID string
		var recordOrder, stateRank int64
		if err := rows.Scan(&field, &value, &provider, &evidence, &observed, &recordID, &recordOrder,
			&stateRank); err != nil {
			return ProviderAliasDetails{}, fmt.Errorf("scan provider alias claim: %w", err)
		}
		if recordOrder > int64(providerAliasRecordBudget) {
			result.Incomplete = true
			continue
		}
		observedAt, err := parseTime(observed)
		if err != nil {
			return ProviderAliasDetails{}, fmt.Errorf("parse provider alias claim observation: %w", err)
		}
		if recordID == "" && len(providerIDs[provider]) == 1 {
			for only := range providerIDs[provider] {
				recordID = only
			}
		}
		if recordID == "" {
			continue
		}
		key := providerAliasKey{provider: provider, externalID: recordID}
		record := records[key]
		if record == nil {
			record = &providerAliasRecord{order: int(recordOrder)}
			records[key] = record
		}
		record.order = min(record.order, int(recordOrder))
		if stateRank == 1 {
			// Claims the record names and unlabeled claims attributed to it
			// are ranked apart; the later instant of the two wins.
			switch {
			case observedAt.After(record.lastSeen):
				record.lastSeen, record.states = observedAt, nil
				fallthrough
			case observedAt.Equal(record.lastSeen):
				record.states = append(record.states, providerClaimState(evidence))
			}
		}
		switch field {
		case "name", "title":
			if !record.named || observedAt.After(record.nameSeen) {
				var name string
				_ = json.Unmarshal([]byte(value), &name)
				record.name, record.nameSeen, record.named = strings.TrimSpace(name), observedAt, true
			}
		case "disambiguation":
			if !record.labeled || observedAt.After(record.disambiguationAt) {
				var label string
				_ = json.Unmarshal([]byte(value), &label)
				record.disambiguation, record.disambiguationAt, record.labeled = strings.TrimSpace(label), observedAt, true
			}
		case "external_alias":
			var listed struct {
				ExternalID string `json:"externalId"`
			}
			if json.Unmarshal([]byte(value), &listed) == nil {
				if id := strings.TrimSpace(listed.ExternalID); id != "" && id != recordID {
					record.lists = append(record.lists, id)
				}
			}
		}
	}
	if err := rows.Err(); err != nil {
		return ProviderAliasDetails{}, fmt.Errorf("iterate provider alias claims: %w", err)
	}

	own := map[providerAliasKey]ProviderAliasStatus{}
	mergedInto := map[providerAliasKey]string{}
	for key, record := range records {
		own[key] = ProviderAliasCurrent
		for _, state := range record.states {
			if state.mergedInto != "" && state.mergedInto != key.externalID && mergedInto[key] == "" {
				mergedInto[key] = state.mergedInto
			}
			if state.deleted && own[key] == ProviderAliasCurrent {
				own[key] = ProviderAliasDeleted
			}
		}
		if mergedInto[key] != "" {
			own[key] = ProviderAliasMerged
		}
	}
	listedBy := providerAliasListings(records, own)

	result.Items = make([]ProviderAliasDetail, 0, len(source.aliases))
	for _, alias := range source.aliases {
		providerKey := aliasProvider(alias)
		key := providerAliasKey{provider: providerKey, externalID: alias.ExternalID}
		detail := ProviderAliasDetail{Namespace: alias.Namespace, ExternalID: alias.ExternalID,
			Status: ProviderAliasUnknown, MergedIntoExternalID: listedBy[key]}
		if record := records[key]; record != nil {
			lastSeen := record.lastSeen
			detail.LastSeenAt, detail.Name, detail.Disambiguation = &lastSeen, record.name, record.disambiguation
			switch detail.Status = own[key]; detail.Status {
			case ProviderAliasMerged:
				detail.MergedIntoExternalID = mergedInto[key]
			case ProviderAliasCurrent, ProviderAliasDeleted:
				// A current record lists the IDs merged into it, deleted or not.
				if detail.MergedIntoExternalID != "" {
					detail.Status = ProviderAliasMerged
				}
			}
		}
		if provider, found := providerByKey[providerKey]; found {
			detail.URL = provider.RecordPageURL(source.kind, alias.ExternalID)
		}
		if source.kind == string(CatalogEntityPerformer) && alias.Namespace == tmdbPersonNamespace {
			detail.URL = TMDBPersonURL(alias.Namespace, alias.ExternalID)
		}
		result.Items = append(result.Items, detail)
	}
	sort.SliceStable(result.Items, func(left, right int) bool {
		a, b := result.Items[left], result.Items[right]
		if providerAliasStatusRank[a.Status] != providerAliasStatusRank[b.Status] {
			return providerAliasStatusRank[a.Status] < providerAliasStatusRank[b.Status]
		}
		if a.Namespace != b.Namespace {
			return a.Namespace < b.Namespace
		}
		return a.ExternalID < b.ExternalID
	})
	return result, nil
}

// providerAliasListings names, for each listed record, the current record
// that lists it as merged into it, the most recently seen lister first.
// Listings between records of one cycle of current records (a strongly
// connected component of the listing graph) are ignored: such merges cannot
// be ordered.
func providerAliasListings(records map[providerAliasKey]*providerAliasRecord,
	own map[providerAliasKey]ProviderAliasStatus) map[providerAliasKey]string {
	listers := make([]providerAliasKey, 0, len(records))
	for key := range records {
		if own[key] == ProviderAliasCurrent {
			listers = append(listers, key)
		}
	}
	sort.Slice(listers, func(left, right int) bool {
		a, b := records[listers[left]], records[listers[right]]
		if a.order != b.order {
			return a.order < b.order
		}
		return listers[left].externalID < listers[right].externalID
	})
	edges := map[providerAliasKey][]providerAliasKey{}
	for _, lister := range listers {
		for _, id := range records[lister].lists {
			listed := providerAliasKey{provider: lister.provider, externalID: id}
			if own[listed] == ProviderAliasCurrent {
				edges[lister] = append(edges[lister], listed)
			}
		}
	}
	component := stronglyConnectedProviderRecords(listers, edges)
	listedBy := map[providerAliasKey]string{}
	for _, lister := range listers {
		for _, id := range records[lister].lists {
			listed := providerAliasKey{provider: lister.provider, externalID: id}
			if _, found := listedBy[listed]; found {
				continue
			}
			if own[listed] == ProviderAliasCurrent && component[listed] == component[lister] {
				continue
			}
			listedBy[listed] = lister.externalID
		}
	}
	return listedBy
}

// stronglyConnectedProviderRecords numbers the strongly connected components
// of the listing graph (Tarjan's algorithm).
func stronglyConnectedProviderRecords(nodes []providerAliasKey,
	edges map[providerAliasKey][]providerAliasKey) map[providerAliasKey]int {
	index, lowLink := map[providerAliasKey]int{}, map[providerAliasKey]int{}
	onStack, component := map[providerAliasKey]bool{}, map[providerAliasKey]int{}
	stack := []providerAliasKey{}
	next, components := 0, 0
	var visit func(providerAliasKey)
	visit = func(node providerAliasKey) {
		index[node], lowLink[node] = next, next
		next++
		stack = append(stack, node)
		onStack[node] = true
		for _, target := range edges[node] {
			if _, seen := index[target]; !seen {
				visit(target)
				lowLink[node] = min(lowLink[node], lowLink[target])
			} else if onStack[target] {
				lowLink[node] = min(lowLink[node], index[target])
			}
		}
		if lowLink[node] == index[node] {
			for {
				top := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				onStack[top] = false
				component[top] = components
				if top == node {
					break
				}
			}
			components++
		}
	}
	for _, node := range nodes {
		if _, seen := index[node]; !seen {
			visit(node)
		}
	}
	return component
}

// RecordPageURL is the provider's web page for one of its records of kind
// (performer, studio, tag or scene), or empty when the provider has no
// record pages (capability RecordPages) or no page for the kind. A stash-box
// instance serves its pages beside its GraphQL endpoint:
// https://stashdb.org/graphql has https://stashdb.org/performers/<id>.
func (provider MetadataProvider) RecordPageURL(kind, externalID string) string {
	if !provider.Capabilities().RecordPages || strings.TrimSpace(externalID) == "" {
		return ""
	}
	collection := map[string]string{string(CatalogEntityPerformer): "performers",
		string(CatalogEntityStudio): "studios", string(CatalogEntityTag): "tags", "scene": "scenes"}[kind]
	if collection == "" {
		return ""
	}
	endpoint, err := url.Parse(strings.TrimSpace(provider.Endpoint))
	if err != nil || (endpoint.Scheme != "https" && endpoint.Scheme != "http") || endpoint.Host == "" ||
		endpoint.User != nil {
		return ""
	}
	base := strings.TrimSuffix(strings.TrimSuffix(endpoint.Path, "/"), "/graphql")
	page := url.URL{Scheme: endpoint.Scheme, Host: endpoint.Host,
		Path: strings.TrimSuffix(base, "/") + "/" + collection + "/" + externalID}
	return page.String()
}
