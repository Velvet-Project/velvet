package storage

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Metadata provider adapters. custom_json, marker_feed, and
// performer_gallery are generic and stay in Core: each fetches from an
// administrator-configured URL and accepts only a Core-defined, versioned
// format (claims envelope, marker feed, performer gallery), so they hold no
// provider knowledge to move. A generic plugin would need hosts chosen after
// review, which the exact-host broker refuses by design, and Core would still
// validate the same formats.
const (
	MetadataProviderAdapterCustomJSON       = "custom_json"
	MetadataProviderAdapterPerformerGallery = "performer_gallery"
	MetadataProviderAdapterMarkerFeed       = "marker_feed"
	// MetadataProviderAdapterStashBox and MetadataProviderAdapterTMDB name
	// retired built-in adapters. A provider is never stored with them: they
	// are accepted on create as aliases of the plugin that replaced them and
	// name the Core claim semantics those plugins' providers keep (see
	// MetadataProvider.ClaimAdapter).
	MetadataProviderAdapterStashBox = "stash_box"
	MetadataProviderAdapterTMDB     = "tmdb"
	// MetadataProviderAdapterPlugin fetches through the WASI plugin named by
	// MetadataProvider.PluginID over the metadata-provider.v1 contract.
	MetadataProviderAdapterPlugin = "plugin"

	// MetadataTimestampTradePluginID replaced the built-in timestamp_trade
	// adapter. Providers it backs keep timestamp.trade's Core semantics:
	// marker fill, scene links, and stash-box enrollment.
	MetadataTimestampTradePluginID = "app.velvetproject.metadata.timestamp-trade"
	// MetadataThePornDBPluginID replaced the built-in tpdb_markers adapter.
	MetadataThePornDBPluginID = "app.velvetproject.metadata.theporndb"
	// MetadataTMDBPluginID and MetadataStashBoxPluginID replaced the
	// built-in tmdb and stash_box adapters. Providers they back keep those
	// adapters' Core semantics: TMDB eligibility and claim expiry, and
	// stash-box matching hints, Match Review, studio candidates, and gallery
	// import.
	MetadataTMDBPluginID     = "app.velvetproject.metadata.tmdb"
	MetadataStashBoxPluginID = "app.velvetproject.metadata.stashbox"
	// MetadataBabepediaPluginID and MetadataBoobpediaPluginID are website
	// plugins: they read performer pages, fill only gaps, refresh on interest,
	// and import their image sets as galleries.
	MetadataBabepediaPluginID = "app.velvetproject.metadata.babepedia"
	MetadataBoobpediaPluginID = "app.velvetproject.metadata.boobpedia"
	MetadataJavDBPluginID     = "app.velvetproject.metadata.javdb"
	// MetadataOMDbPluginID is the general-content movie and episode connector.
	// It looks up a known IMDb title ID and does not search a library.
	MetadataOMDbPluginID = "app.velvetproject.metadata.omdb"

	// The claim semantics of retired built-in adapters. Each name is still
	// accepted on create as an alias of its plugin-backed provider.
	metadataClaimsTimestampTrade = "timestamp_trade"
	metadataClaimsTPDBMarkers    = "tpdb_markers"

	MetadataContentProfileUnspecified = "unspecified"
	MetadataContentProfileGeneral     = "general"
	MetadataContentProfileAdult       = "adult"

	MetadataResolutionClaim    = "provider_claim"
	MetadataResolutionOverride = "user_override"

	MetadataProviderCreated             = "created"
	MetadataProviderPolicyUpdated       = "policy_updated"
	MetadataProviderClaimsAccumulated   = "claims_accumulated"
	MetadataProviderSceneFoldReversed   = "performer_scene_fold_reversed"
	MetadataProviderRunRequested        = "run_requested"
	MetadataProviderRunCompleted        = "run_completed"
	MetadataProviderRunFailed           = "run_failed"
	MetadataProviderRunDenied           = "run_denied"
	MetadataProviderGalleryImportFailed = "gallery_import_failed"
	MetadataProviderHostsApproved       = "hosts_approved"
	MetadataProviderHoldCleared         = "hold_cleared"
	// MetadataProviderDiscoveryRequested records an operator's search of a
	// library's existing scenes (Search existing scenes).
	MetadataProviderDiscoveryRequested = "discovery_requested"
)

// metadataProviderRunEventActions are the per-run history entries retention
// may prune; provider setup, policy, approval, and match review events stay.
var metadataProviderRunEventActions = []string{MetadataProviderRunRequested, MetadataProviderRunCompleted,
	MetadataProviderRunFailed, MetadataProviderRunDenied, MetadataProviderClaimsAccumulated,
	MetadataProviderGalleryImportFailed, "gallery_imported"}

// PruneMetadataProviderRunEvents deletes up to limit per-run history events
// recorded before the cutoff, oldest first.
func (database *Database) PruneMetadataProviderRunEvents(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 10_000 {
		return 0, ErrMetadataProviderInvalid
	}
	arguments := []any{formatTime(before.UTC())}
	for _, action := range metadataProviderRunEventActions {
		arguments = append(arguments, action)
	}
	arguments = append(arguments, limit)
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_events WHERE id IN (
		SELECT id FROM metadata_provider_events WHERE occurred_at < ? AND action IN (?,?,?,?,?,?,?)
		ORDER BY occurred_at LIMIT ?)`), arguments...)
	if err != nil {
		return 0, fmt.Errorf("prune metadata provider run events: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned metadata provider run events: %w", err)
	}
	return deleted, nil
}

// metadataPluginIDPattern is the extension identifier grammar.
var metadataPluginIDPattern = regexp.MustCompile(`^[a-z][a-z0-9]*(?:[.-][a-z0-9]+)*$`)

var (
	ErrMetadataProviderNotFound   = errors.New("metadata provider not found")
	ErrMetadataProviderInvalid    = errors.New("invalid metadata provider")
	ErrMetadataClaimInvalid       = errors.New("invalid metadata claim")
	ErrMetadataResolutionNotFound = errors.New("metadata resolution not found")
	ErrMetadataOverrideNotFound   = errors.New("metadata override not found")
	ErrMetadataMatchNotFound      = errors.New("metadata match candidate not found")
	ErrMetadataMatchOwned         = errors.New("metadata match already belongs to another entity")
	// ErrMetadataMatchAmbiguous: replacing a scene studio found several
	// local studios with the provider studio's name.
	ErrMetadataMatchAmbiguous = errors.New("metadata match names several local entities")
	// ErrMetadataMatchStale: a studio conflict was decided against a scene
	// studio the scene no longer has; the item now shows the current one.
	ErrMetadataMatchStale = errors.New("metadata match review is out of date")
	// ErrMetadataDiscoveryUnsupported refuses a search of existing scenes
	// with a provider that does not declare SceneDiscovery.
	ErrMetadataDiscoveryUnsupported = errors.New("metadata provider does not search for scenes")
	// ErrMetadataProviderNotEnabled refuses a search of existing scenes with
	// a provider that is disabled or has outbound access off.
	ErrMetadataProviderNotEnabled = errors.New("metadata provider is not enabled")
)

// Metadata provider refresh policies. full refreshes every linked entity on
// the provider's interval; on_interest refreshes an entity only after someone
// plays a scene with it or opens its page, then not again within the interval.
const (
	MetadataRefreshPolicyFull       = "full"
	MetadataRefreshPolicyOnInterest = "on_interest"
)

type MetadataProvider struct {
	ID, LibraryID, Key, Name, Version, Endpoint, SecretReference string
	Adapter, ContentProfile                                      string
	// PluginID names the backing plugin when Adapter is plugin and is
	// empty for every built-in adapter.
	PluginID      string
	AllowedFields []string
	ImageHosts    []string
	// HostApprovals are the administrator's grants of this provider's
	// endpoint and image hosts to a plugin that declares
	// providerEndpointHosts. See ApprovedProviderHosts.
	HostApprovals                                                []MetadataProviderHostApproval
	Enabled, OutboundEnabled, IncludeDrafts, IncludeFingerprints bool
	AutoGalleryPull                                              bool
	Timeout                                                      time.Duration
	MaxRetries, RequestBudget                                    int
	RefreshIntervalHours                                         int
	RefreshPolicy                                                string
	MaxResultBytes                                               int64
	TermsAcceptedAt                                              *time.Time
	// HoldUntil is the end of the provider's Provider Hold as stored, or
	// nil when it has none. A past end means the hold is over.
	HoldUntil            *time.Time
	Connection           MetadataProviderConnectionSettings
	CreatedAt, UpdatedAt time.Time
}

// MetadataProviderConnectionSettings are a plugin connection's settings: the
// administrator's local-network confirmation and the enabled connection options.
type MetadataProviderConnectionSettings struct {
	LocalNetworkConfirmedAt *time.Time `json:"localNetworkConfirmedAt,omitempty"`
	LocalNetworkConfirmedBy string     `json:"localNetworkConfirmedBy,omitempty"`
	Options                 []string   `json:"options,omitempty"`
}

// LocalNetwork reports whether an administrator confirmed a local-network base URL.
func (settings MetadataProviderConnectionSettings) LocalNetwork() bool {
	return settings.LocalNetworkConfirmedAt != nil
}

var metadataConnectionOptionPattern = regexp.MustCompile(`^[a-z][A-Za-z0-9]{0,39}$`)

type CreateMetadataProviderParams struct {
	EditProviderID                                           string
	LibraryID, Key, Name, Version, Endpoint, SecretReference string
	Adapter, ContentProfile, PluginID                        string
	AllowedFields                                            []string
	ImageHosts                                               []string
	// HostApprovals approves, at creation, hosts among the endpoint host and
	// image hosts; presets approve their own preset hosts.
	HostApprovals                                       []string
	OutboundEnabled, IncludeDrafts, IncludeFingerprints bool
	AutoGalleryPull                                     bool
	Timeout                                             time.Duration
	MaxRetries, RequestBudget                           int
	RefreshIntervalHours                                int
	MaxResultBytes                                      int64
	TermsAcceptedAt                                     *time.Time
	RefreshPolicy                                       string
	// Connection holds a plugin connection's settings; the confirmation
	// actor is the creating actor.
	Connection MetadataProviderConnectionSettings
	// IdentityURLs are profile URL patterns from the provider plugin's
	// manifest; setup links performers whose stored URLs match.
	IdentityURLs []string
	// SearchExisting asks a connection to search every library's existing
	// scenes now. Only a SceneDiscovery provider can; without it, existing
	// scenes are left to the Search existing scenes action and new scenes
	// to the scanner.
	SearchExisting bool
}

type UpdateMetadataProviderPolicyParams struct {
	OutboundEnabled, IncludeDrafts, IncludeFingerprints bool
	AutoGalleryPull                                     bool
	RefreshIntervalHours                                int
	ContentProfile                                      string
	// SearchExisting asks an outbound SceneDiscovery provider to search the
	// library's existing scenes now. Enabling never does so by itself.
	SearchExisting bool
}

// MetadataProviderCredentialSealer seals a credential after storage has allocated its stable row reference.
type MetadataProviderCredentialSealer func(reference, host string) (nonce, ciphertext string, err error)

type MetadataProviderEvent struct {
	ID, ProviderID, LibraryID, Action, Actor, EntityID string
	DetailJSON                                         json.RawMessage
	OccurredAt                                         time.Time
}

type ProviderMetadataClaim struct {
	// FilmLookupID is the movie ID supplied to the provider by Core, never a title search result.
	FilmLookupID            string `json:"-"`
	Field                   string
	ValueJSON, EvidenceJSON json.RawMessage
	// TitleLanguage is the provider's declared title language for the
	// marker titles a marker_set carries.
	TitleLanguage string
	Confidence    float64
	Authority     int64
	ObservedAt    time.Time
}

type MetadataOverride struct {
	ID, EntityID, Field, Actor, ClearedBy string
	ValueJSON                             json.RawMessage
	CreatedAt                             time.Time
	ClearedAt                             *time.Time
}

type SetMetadataOverrideParams struct {
	EntityID, Field, Actor string
	ValueJSON              json.RawMessage
}

type MetadataResolution struct {
	EntityID, Field, Source, ProviderKey, ProviderVersion, Reason string
	ClaimID, OverrideID                                           *string
	ValueJSON                                                     json.RawMessage
	Confidence                                                    float64
	Authority, CandidateCount                                     int64
	ObservedAt                                                    time.Time
}

func (database *Database) CreateMetadataProvider(ctx context.Context, params CreateMetadataProviderParams) (MetadataProvider, error) {
	return database.createMetadataProvider(ctx, params, "", "", nil, "system", false)
}

// CreateSealedMetadataProvider creates one library's provider for actor with
// outbound access enabled. When seal is set, it seals the provider's
// credential once the row reference exists, bound to the endpoint host.
func (database *Database) CreateSealedMetadataProvider(ctx context.Context, params CreateMetadataProviderParams,
	seal MetadataProviderCredentialSealer, actor string) (MetadataProvider, error) {
	return database.createMetadataProvider(ctx, params, "", "", seal, actor, true)
}

func (database *Database) CreateMetadataProviderWithCredential(ctx context.Context, params CreateMetadataProviderParams,
	nonce, ciphertext, actor string, outboundEnabled bool) (MetadataProvider, error) {
	if strings.TrimSpace(nonce) == "" || len(nonce) > 64 || strings.TrimSpace(ciphertext) == "" || len(ciphertext) > 16384 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	return database.createMetadataProvider(ctx, params, nonce, ciphertext, nil, actor, outboundEnabled)
}

// UpsertMetadataProviderConnection stores one provider connection for every library. Provider
// policies and catalog evidence remain library-scoped, while the operator manages credentials once.
func (database *Database) UpsertMetadataProviderConnection(ctx context.Context, params CreateMetadataProviderParams,
	seal MetadataProviderCredentialSealer, actor string) (MetadataProvider, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" || len(actor) > 191 || seal == nil {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	provider, err := normalizeMetadataProvider(params)
	if err != nil {
		return MetadataProvider{}, err
	}
	if params.AutoGalleryPull {
		if len(provider.ImageHosts) == 0 ||
			!metadataAdapterFieldsValid(provider.claimAdapter(), provider.AllowedFields, true) {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		provider.AutoGalleryPull = true
	}
	if params.EditProviderID != "" {
		if provider.Key != "tmdb" || provider.PluginID != MetadataTMDBPluginID || params.SearchExisting {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		return database.editTMDBConnection(ctx, params.EditProviderID, provider, seal, actor)
	}
	if !metadataConnectionProviderKey(provider.Key) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if params.SearchExisting && !provider.Capabilities().SceneDiscovery {
		return MetadataProvider{}, ErrMetadataDiscoveryUnsupported
	}
	libraries, err := database.ListLibraries(ctx)
	if err != nil {
		return MetadataProvider{}, err
	}
	if len(libraries) == 0 {
		return MetadataProvider{}, ErrLibraryNotFound
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataProvider{}, fmt.Errorf("begin metadata provider connection: %w", err)
	}
	defer func() { _ = tx.Rollback() }()

	now := time.Now().UTC()
	stampMetadataHostApprovals(provider.HostApprovals, actor, now)
	allowed, _ := json.Marshal(provider.AllowedFields)
	var requested MetadataProvider
	for _, library := range libraries {
		var providerID string
		err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM metadata_providers
			WHERE library_id=? AND provider_key=?`), library.ID, provider.Key).Scan(&providerID)
		if errors.Is(err, sql.ErrNoRows) {
			providerID, err = newUUIDv7()
			if err != nil {
				return MetadataProvider{}, fmt.Errorf("create metadata provider identifier: %w", err)
			}
			if _, err = tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_providers
				(id,library_id,provider_key,name,provider_version,endpoint,secret_reference,allowed_fields_json,
				enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,max_result_bytes,
				created_at,updated_at,adapter_kind,content_profile,request_budget,auto_gallery_pull,
				refresh_interval_hours,terms_accepted_at,image_hosts_json,plugin_id,approved_hosts_json,refresh_policy)
				VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`), providerID, library.ID, provider.Key,
				provider.Name, provider.Version, provider.Endpoint, "stored:"+providerID, string(allowed), true, true,
				false, provider.IncludeFingerprints, provider.Timeout.Milliseconds(), provider.MaxRetries, provider.MaxResultBytes,
				formatTime(now), formatTime(now), provider.Adapter, provider.ContentProfile, provider.RequestBudget,
				provider.AutoGalleryPull, provider.RefreshIntervalHours, nullableTime(provider.TermsAcceptedAt),
				mustMetadataJSON(provider.ImageHosts), provider.PluginID, mustMetadataJSON(provider.HostApprovals),
				provider.RefreshPolicy); err != nil {
				return MetadataProvider{}, fmt.Errorf("create library metadata provider connection: %w", err)
			}
		} else if err != nil {
			return MetadataProvider{}, fmt.Errorf("find library metadata provider connection: %w", err)
		} else if _, err = tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET name=?,provider_version=?,
			endpoint=?,secret_reference=?,allowed_fields_json=?,enabled=?,outbound_enabled=?,include_fingerprints=?,timeout_ms=?,max_retries=?,
			max_result_bytes=?,updated_at=?,adapter_kind=?,content_profile=?,request_budget=?,auto_gallery_pull=?,terms_accepted_at=?,image_hosts_json=?,
			plugin_id=?,approved_hosts_json=?,refresh_policy=? WHERE id=?`), provider.Name, provider.Version, provider.Endpoint, "stored:"+providerID, string(allowed), true, true,
			provider.IncludeFingerprints, provider.Timeout.Milliseconds(), provider.MaxRetries, provider.MaxResultBytes, formatTime(now), provider.Adapter,
			provider.ContentProfile, provider.RequestBudget, provider.AutoGalleryPull, nullableTime(provider.TermsAcceptedAt),
			mustMetadataJSON(provider.ImageHosts), provider.PluginID, mustMetadataJSON(provider.HostApprovals), provider.RefreshPolicy, providerID); err != nil {
			return MetadataProvider{}, fmt.Errorf("update library metadata provider connection: %w", err)
		}
		reference := "stored:" + providerID
		host := metadataProviderEndpointHost(provider.Endpoint)
		nonce, ciphertext, sealErr := seal(reference, host)
		if sealErr != nil || strings.TrimSpace(nonce) == "" || len(nonce) > 64 || strings.TrimSpace(ciphertext) == "" || len(ciphertext) > 16384 {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_credentials WHERE provider_id=?`), providerID); err != nil {
			return MetadataProvider{}, fmt.Errorf("replace metadata provider credential: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_credentials
			(provider_id,nonce,ciphertext,endpoint_host,created_at,updated_at) VALUES (?,?,?,?,?,?)`), providerID, nonce,
			ciphertext, host, formatTime(now), formatTime(now)); err != nil {
			return MetadataProvider{}, fmt.Errorf("store metadata provider credential: %w", err)
		}
		if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: providerID,
			LibraryID: library.ID, Action: MetadataProviderCreated, Actor: actor,
			DetailJSON: safeMetadataProviderCreatedDetail(true), OccurredAt: now}); err != nil {
			return MetadataProvider{}, err
		}
		capabilities := provider.Capabilities()
		// Existing scenes are searched only when the operator asked; a
		// reconnect or credential change searches nothing.
		if params.SearchExisting {
			if _, err := database.queueMetadataDiscoveryBackfillTx(ctx, tx, providerID, library.ID, now); err != nil {
				return MetadataProvider{}, err
			}
		}
		if capabilities.RefreshBackfill {
			if err := database.queueMetadataRefreshBackfillTx(ctx, tx, providerID, library.ID, now); err != nil {
				return MetadataProvider{}, err
			}
		} else if capabilities.LinkedSceneEnrolment {
			if err := database.enrollTimestampTradeLibraryTx(ctx, tx, providerID, library.ID, now); err != nil {
				return MetadataProvider{}, err
			}
		} else if !provider.OutboundEnabled {
			if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_targets
				WHERE provider_id=? AND purpose<>'discovery'`), providerID); err != nil {
				return MetadataProvider{}, fmt.Errorf("disable metadata refresh targets: %w", err)
			}
			if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_backfills
				WHERE provider_id=?`), providerID); err != nil {
				return MetadataProvider{}, fmt.Errorf("disable metadata refresh enrollment: %w", err)
			}
		}
		linked := provider
		linked.ID, linked.LibraryID = providerID, library.ID
		if err := database.backfillMetadataIdentityAliasesTx(ctx, tx, linked, params.IdentityURLs); err != nil {
			return MetadataProvider{}, err
		}
		if library.ID == params.LibraryID {
			requested = provider
			requested.ID, requested.LibraryID, requested.SecretReference = providerID, library.ID, "stored:"+providerID
			requested.Enabled, requested.OutboundEnabled = true, true
			requested.CreatedAt, requested.UpdatedAt = now, now
		}
	}
	if requested.ID == "" {
		return MetadataProvider{}, ErrLibraryNotFound
	}
	if err := tx.Commit(); err != nil {
		return MetadataProvider{}, fmt.Errorf("commit metadata provider connection: %w", err)
	}
	return requested, nil
}

// A plugin connection belongs to one library. Never fall through to the
// shared preset upsert if the original row disappeared or belongs elsewhere.
func (database *Database) editTMDBConnection(ctx context.Context, id string, input MetadataProvider, seal MetadataProviderCredentialSealer, actor string) (MetadataProvider, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataProvider{}, err
	}
	defer func() { _ = tx.Rollback() }()
	now := time.Now().UTC()
	host := metadataProviderEndpointHost(input.Endpoint)
	reference := "stored:" + id
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET endpoint=?, updated_at=?
 WHERE id=? AND library_id=? AND plugin_id=? AND adapter_kind=? AND provider_key LIKE 'plugin-%' AND secret_reference=?`), input.Endpoint, formatTime(now), id, input.LibraryID, MetadataTMDBPluginID, MetadataProviderAdapterPlugin, reference)
	if err != nil {
		return MetadataProvider{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	nonce, ciphertext, err := seal(reference, host)
	if err != nil || strings.TrimSpace(nonce) == "" || len(nonce) > 64 || strings.TrimSpace(ciphertext) == "" || len(ciphertext) > 16384 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	result, err = tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_credentials SET nonce=?,ciphertext=?,endpoint_host=?,updated_at=? WHERE provider_id=?`), nonce, ciphertext, host, formatTime(now), id)
	if err != nil {
		return MetadataProvider{}, err
	}
	if n, err := result.RowsAffected(); err != nil || n != 1 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: id, LibraryID: input.LibraryID, Action: MetadataProviderPolicyUpdated, Actor: actor, DetailJSON: json.RawMessage("{}"), OccurredAt: now}); err != nil {
		return MetadataProvider{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetadataProvider{}, err
	}
	return database.GetMetadataProvider(ctx, id)
}

func (database *Database) inheritMetadataProviderConnections(ctx context.Context, tx *sql.Tx, libraryID string, now time.Time) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, library_id, provider_key, name,
		provider_version, endpoint, secret_reference, allowed_fields_json, enabled, outbound_enabled,
		include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes, created_at, updated_at,
		adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours, terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json
		FROM metadata_providers p WHERE provider_key IN (`+sqlPlaceholders(len(metadataConnectionProviderKeys))+`)
        OR (adapter_kind='plugin' AND provider_key LIKE 'plugin-%' AND plugin_id <> ''
          AND NOT EXISTS (SELECT 1 FROM libraries l WHERE l.id<>? AND NOT EXISTS (
            SELECT 1 FROM metadata_providers peer WHERE peer.library_id=l.id AND peer.provider_key=p.provider_key
              AND peer.plugin_id=p.plugin_id AND peer.endpoint=p.endpoint AND peer.enabled=p.enabled
              AND peer.outbound_enabled=p.outbound_enabled AND peer.allowed_fields_json=p.allowed_fields_json
              AND peer.auto_gallery_pull=p.auto_gallery_pull AND peer.image_hosts_json=p.image_hosts_json
              AND peer.connection_settings_json IS NOT DISTINCT FROM p.connection_settings_json)))
		ORDER BY provider_key, created_at, id`), append(metadataConnectionProviderKeyArguments(), libraryID)...)
	if err != nil {
		return fmt.Errorf("list global metadata provider connections: %w", err)
	}
	representatives := make([]MetadataProvider, 0, 3)
	seen := map[string]struct{}{}
	for rows.Next() {
		provider, scanErr := database.scanMetadataProvider(rows)
		if scanErr != nil {
			_ = rows.Close()
			return scanErr
		}
		// The generic setup flow also supports plugins without a credential.
		// Never propagate an environment reference or a library-specific endpoint.
		publicPlugin := strings.HasPrefix(provider.Key, "plugin-") && provider.Adapter == MetadataProviderAdapterPlugin && provider.SecretReference == ""
		if _, ok := seen[provider.Key]; !ok && (publicPlugin || strings.HasPrefix(provider.SecretReference, "stored:")) {
			seen[provider.Key] = struct{}{}
			representatives = append(representatives, provider)
		}
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close global metadata provider connections: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate global metadata provider connections: %w", err)
	}
	for _, source := range representatives {
		providerID, err := newUUIDv7()
		if err != nil {
			return fmt.Errorf("create inherited metadata provider identifier: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_providers
			(id,library_id,provider_key,name,provider_version,endpoint,secret_reference,allowed_fields_json,
			enabled,outbound_enabled,include_drafts,include_fingerprints,timeout_ms,max_retries,max_result_bytes,
			created_at,updated_at,adapter_kind,content_profile,request_budget,auto_gallery_pull,
			refresh_interval_hours,terms_accepted_at,image_hosts_json,plugin_id,approved_hosts_json,refresh_policy,connection_settings_json,hold_until)
			VALUES (?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?,?)`), providerID, libraryID, source.Key, source.Name,
			source.Version, source.Endpoint, source.SecretReference, mustMetadataJSON(source.AllowedFields), source.Enabled,
			source.OutboundEnabled, source.IncludeDrafts, source.IncludeFingerprints, source.Timeout.Milliseconds(),
			source.MaxRetries, source.MaxResultBytes, formatTime(now), formatTime(now), source.Adapter,
			source.ContentProfile, source.RequestBudget, source.AutoGalleryPull, source.RefreshIntervalHours,
			nullableTime(source.TermsAcceptedAt), mustMetadataJSON(source.ImageHosts), source.PluginID,
			mustMetadataJSON(source.HostApprovals), source.RefreshPolicy, source.Connection.encoded(), nullableTime(source.HoldUntil)); err != nil {
			return fmt.Errorf("inherit metadata provider connection: %w", err)
		}
		if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: providerID,
			LibraryID: libraryID, Action: MetadataProviderCreated, Actor: "system:library-inheritance",
			DetailJSON: safeMetadataProviderCreatedDetail(source.OutboundEnabled), OccurredAt: now}); err != nil {
			return err
		}
		// An inherited connection searches no existing scenes; the scanner
		// enrolls the library's new scenes.
	}
	return nil
}

func (database *Database) createMetadataProvider(ctx context.Context, params CreateMetadataProviderParams,
	nonce, ciphertext string, seal MetadataProviderCredentialSealer, actor string, outboundEnabled bool) (MetadataProvider, error) {
	actor = strings.TrimSpace(actor)
	if actor == "" || len(actor) > 255 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	provider, err := normalizeMetadataProvider(params)
	if err != nil {
		return MetadataProvider{}, err
	}
	provider.OutboundEnabled = outboundEnabled
	provider.IncludeDrafts = false
	provider.IncludeFingerprints = false
	provider.AutoGalleryPull = false
	provider.RefreshIntervalHours = 24
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataProvider{}, fmt.Errorf("begin metadata provider creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM libraries WHERE id = ?`), provider.LibraryID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetadataProvider{}, ErrLibraryNotFound
		}
		return MetadataProvider{}, fmt.Errorf("find metadata provider library: %w", err)
	}
	provider.ID, err = newUUIDv7()
	if err != nil {
		return MetadataProvider{}, fmt.Errorf("create metadata provider identifier: %w", err)
	}
	provider.Enabled = true
	if seal != nil {
		var sealErr error
		nonce, ciphertext, sealErr = seal("stored:"+provider.ID, metadataProviderEndpointHost(provider.Endpoint))
		if sealErr != nil || strings.TrimSpace(nonce) == "" || len(nonce) > 64 || strings.TrimSpace(ciphertext) == "" || len(ciphertext) > 16384 {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
	}
	if nonce != "" {
		provider.SecretReference = "stored:" + provider.ID
	}
	provider.CreatedAt = time.Now().UTC()
	provider.UpdatedAt = provider.CreatedAt
	stampMetadataHostApprovals(provider.HostApprovals, actor, provider.CreatedAt)
	if provider.Connection.LocalNetwork() {
		provider.Connection.LocalNetworkConfirmedBy = actor
	}
	allowed, _ := json.Marshal(provider.AllowedFields)
	// The settings column is named only when set, so a provider without
	// settings is created the same way on every schema.
	settingsColumn, settingsValue, settings := "", "", []any{}
	if encoded := provider.Connection.encoded(); encoded != nil {
		settingsColumn, settingsValue, settings = ", connection_settings_json", ", ?", []any{encoded}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_providers
		(id, library_id, provider_key, name, provider_version, endpoint, secret_reference,
		allowed_fields_json, enabled, outbound_enabled, include_drafts, include_fingerprints,
		timeout_ms, max_retries, max_result_bytes, created_at, updated_at, adapter_kind, content_profile,
		request_budget, auto_gallery_pull, refresh_interval_hours, terms_accepted_at, image_hosts_json, plugin_id,
		approved_hosts_json, refresh_policy`+settingsColumn+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?`+settingsValue+`)`), append([]any{provider.ID, provider.LibraryID,
		provider.Key, provider.Name, provider.Version, provider.Endpoint, provider.SecretReference, string(allowed),
		provider.Enabled, provider.OutboundEnabled, provider.IncludeDrafts, provider.IncludeFingerprints,
		provider.Timeout.Milliseconds(), provider.MaxRetries, provider.MaxResultBytes,
		formatTime(provider.CreatedAt), formatTime(provider.UpdatedAt), provider.Adapter, provider.ContentProfile,
		provider.RequestBudget, provider.AutoGalleryPull, provider.RefreshIntervalHours,
		nullableTime(provider.TermsAcceptedAt), mustMetadataJSON(provider.ImageHosts), provider.PluginID,
		mustMetadataJSON(provider.HostApprovals), provider.RefreshPolicy}, settings...)...); err != nil {
		if isUniqueConstraintError(err) {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		return MetadataProvider{}, fmt.Errorf("create metadata provider: %w", err)
	}
	if nonce != "" {
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_credentials
			(provider_id, nonce, ciphertext, endpoint_host, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?)`),
			provider.ID, nonce, ciphertext, metadataProviderEndpointHost(provider.Endpoint), formatTime(provider.CreatedAt), formatTime(provider.UpdatedAt)); err != nil {
			return MetadataProvider{}, fmt.Errorf("store metadata provider credential: %w", err)
		}
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{
		ProviderID: provider.ID, LibraryID: provider.LibraryID, Action: MetadataProviderCreated,
		Actor: actor, DetailJSON: safeMetadataProviderCreatedDetail(provider.OutboundEnabled), OccurredAt: provider.CreatedAt,
	}); err != nil {
		return MetadataProvider{}, err
	}
	// Creating a provider searches no existing scenes.
	if err := tx.Commit(); err != nil {
		return MetadataProvider{}, fmt.Errorf("commit metadata provider creation: %w", err)
	}
	return provider, nil
}

// metadataConnectionProviderKeys are the presets an administrator connects
// once for every library. A key names a preset connection, not a
// capability: what a connection does follows its declared capabilities.
var metadataConnectionProviderKeys = []string{"stashdb", "theporndb", "fansdb", "tmdb", "timestamp_trade",
	"babepedia", "boobpedia", "javdb"}

func metadataConnectionProviderKey(key string) bool {
	return slices.Contains(metadataConnectionProviderKeys, key)
}

func metadataConnectionProviderKeyArguments() []any {
	arguments := make([]any, 0, len(metadataConnectionProviderKeys))
	for _, key := range metadataConnectionProviderKeys {
		arguments = append(arguments, key)
	}
	return arguments
}

// queueMetadataDiscoveryBackfillTx queues, or restarts, a search of the
// library's existing scenes by one SceneDiscovery provider. It reports
// whether a search is queued: a library with no scenes has nothing to search.
// A queued search restarts from the first scene in one statement, so a
// conflict never aborts a PostgreSQL transaction.
func (database *Database) queueMetadataDiscoveryBackfillTx(ctx context.Context, tx *sql.Tx,
	providerID, libraryID string, now time.Time) (bool, error) {
	result, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_discovery_backfills
		(provider_id,library_id,after_scene_id,updated_at) SELECT ?,?,?,? WHERE EXISTS (
			SELECT 1 FROM scenes WHERE library_id=?
		) ON CONFLICT (provider_id) DO UPDATE SET library_id=excluded.library_id,
		after_scene_id='',updated_at=excluded.updated_at`), providerID, libraryID, "", formatTime(now), libraryID)
	if err != nil {
		return false, fmt.Errorf("queue metadata discovery enrollment: %w", err)
	}
	queued, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("inspect metadata discovery enrollment: %w", err)
	}
	return queued > 0, nil
}

// QueueMetadataProviderDiscovery is the Search existing scenes action: it
// queues a search of the provider's library's existing scenes, the same
// search enabling with searchExisting queues. The provider must declare
// SceneDiscovery and be enabled with outbound access. It reports whether a
// search was queued (false when the library has no scenes) and records the
// request as a provider event.
func (database *Database) QueueMetadataProviderDiscovery(ctx context.Context, providerID, actor string) (bool, error) {
	actor = strings.TrimSpace(actor)
	if providerID == "" || actor == "" || len(actor) > 191 {
		return false, ErrMetadataProviderInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return false, fmt.Errorf("begin metadata discovery request: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var libraryID, adapter, pluginID string
	var enabled, outbound bool
	err = tx.QueryRowContext(ctx, database.bind(`SELECT library_id,adapter_kind,plugin_id,enabled,outbound_enabled
		FROM metadata_providers WHERE id=?`), providerID).Scan(&libraryID, &adapter, &pluginID, &enabled, &outbound)
	if errors.Is(err, sql.ErrNoRows) {
		return false, ErrMetadataProviderNotFound
	}
	if err != nil {
		return false, fmt.Errorf("find metadata discovery provider: %w", err)
	}
	if !metadataProviderCapabilities(adapter, pluginID).SceneDiscovery {
		return false, ErrMetadataDiscoveryUnsupported
	}
	if !enabled || !outbound {
		return false, ErrMetadataProviderNotEnabled
	}
	now := time.Now().UTC()
	queued, err := database.queueMetadataDiscoveryBackfillTx(ctx, tx, providerID, libraryID, now)
	if err != nil {
		return false, err
	}
	detail, _ := json.Marshal(map[string]any{"queued": queued})
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: providerID,
		LibraryID: libraryID, Action: MetadataProviderDiscoveryRequested, Actor: actor, DetailJSON: detail,
		OccurredAt: now}); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, fmt.Errorf("commit metadata discovery request: %w", err)
	}
	return queued, nil
}

func safeMetadataProviderCreatedDetail(outboundEnabled bool) json.RawMessage {
	if outboundEnabled {
		return json.RawMessage(`{"outboundEnabled":true}`)
	}
	return json.RawMessage(`{"outboundEnabled":false}`)
}

func (database *Database) GetMetadataProviderCredential(ctx context.Context, reference string) (string, string, string, error) {
	reference = strings.TrimSpace(reference)
	if !strings.HasPrefix(reference, "stored:") || len(reference) != len("stored:")+36 {
		return "", "", "", ErrMetadataProviderInvalid
	}
	var nonce, ciphertext, host string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT nonce, ciphertext, endpoint_host
		FROM metadata_provider_credentials WHERE provider_id = ?`), strings.TrimPrefix(reference, "stored:")).Scan(&nonce, &ciphertext, &host)
	if errors.Is(err, sql.ErrNoRows) {
		return "", "", "", ErrMetadataProviderNotFound
	}
	if err != nil {
		return "", "", "", fmt.Errorf("read metadata provider credential: %w", err)
	}
	return nonce, ciphertext, host, nil
}

// DeleteExtensionData removes the stored credentials of every metadata
// provider backed by pluginID, so a plugin installed under that ID from
// another origin never receives them. The providers stay and need a new key.
func (database *Database) DeleteExtensionData(ctx context.Context, pluginID string) error {
	if !metadataPluginIDPattern.MatchString(pluginID) {
		return ErrMetadataProviderInvalid
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_credentials
		WHERE provider_id IN (SELECT id FROM metadata_providers WHERE plugin_id = ?)`), pluginID); err != nil {
		return fmt.Errorf("delete plugin provider credentials: %w", err)
	}
	return nil
}

// UpgradeMetadataProviderCredentials backfills endpoint hosts and re-seals legacy ciphertexts.
func (database *Database) UpgradeMetadataProviderCredentials(ctx context.Context,
	reencrypt func(reference, host, nonce, ciphertext string) (string, string, error)) (int, error) {
	if reencrypt == nil {
		return 0, ErrMetadataProviderInvalid
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT c.provider_id,c.nonce,c.ciphertext,c.endpoint_host,p.endpoint
		FROM metadata_provider_credentials c JOIN metadata_providers p ON p.id=c.provider_id ORDER BY c.provider_id`))
	if err != nil {
		return 0, fmt.Errorf("list metadata provider credentials: %w", err)
	}
	defer rows.Close()
	type credential struct {
		id, nonce, ciphertext, host string
		changed                     bool
	}
	credentials := []credential{}
	for rows.Next() {
		var item credential
		var endpoint string
		if err := rows.Scan(&item.id, &item.nonce, &item.ciphertext, &item.host, &endpoint); err != nil {
			return 0, fmt.Errorf("scan metadata provider credential: %w", err)
		}
		if item.host == "" {
			item.host = metadataProviderEndpointHost(endpoint)
			item.changed = true
		}
		credentials = append(credentials, item)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate metadata provider credentials: %w", err)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin metadata credential upgrade: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	upgraded := 0
	for _, item := range credentials {
		if !strings.HasPrefix(item.ciphertext, "v2:") {
			var sealErr error
			item.nonce, item.ciphertext, sealErr = reencrypt("stored:"+item.id, item.host, item.nonce, item.ciphertext)
			if sealErr != nil {
				return 0, fmt.Errorf("upgrade metadata provider credential: %w", sealErr)
			}
			upgraded++
			item.changed = true
		}
		if !item.changed {
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_provider_credentials SET nonce=?,ciphertext=?,endpoint_host=?,updated_at=?
			WHERE provider_id=?`), item.nonce, item.ciphertext, item.host, formatTime(time.Now().UTC()), item.id); err != nil {
			return 0, fmt.Errorf("update metadata provider credential: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit metadata credential upgrade: %w", err)
	}
	return upgraded, nil
}

func metadataProviderEndpointHost(endpoint string) string {
	parsed, err := url.Parse(strings.TrimSpace(endpoint))
	if err != nil {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func (database *Database) UpdateMetadataProviderPolicy(ctx context.Context, id string, params UpdateMetadataProviderPolicyParams, actor string) (MetadataProvider, error) {
	actor = strings.TrimSpace(actor)
	if id == "" || actor == "" || len(actor) > 191 ||
		((params.IncludeDrafts || params.IncludeFingerprints) && !params.OutboundEnabled) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataProvider{}, fmt.Errorf("begin metadata provider policy update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	provider, err := database.scanMetadataProvider(tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), id))
	if err != nil {
		return MetadataProvider{}, err
	}
	if params.ContentProfile == "" {
		params.ContentProfile = provider.ContentProfile
	}
	if params.RefreshIntervalHours == 0 {
		params.RefreshIntervalHours = provider.RefreshIntervalHours
	}
	if params.OutboundEnabled && provider.Endpoint == "" {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if !validMetadataContentProfile(params.ContentProfile) || params.RefreshIntervalHours < 6 || params.RefreshIntervalHours > 720 ||
		(provider.Capabilities().GeneralContentOnly && params.ContentProfile != MetadataContentProfileGeneral) ||
		(params.AutoGalleryPull && (!params.OutboundEnabled ||
			!provider.ImportsProviderGalleries() || len(provider.ImageHosts) == 0)) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if !metadataAdapterFieldsValid(provider.claimAdapter(), provider.AllowedFields, params.AutoGalleryPull) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if params.SearchExisting && !params.OutboundEnabled {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if params.SearchExisting && !provider.Capabilities().SceneDiscovery {
		return MetadataProvider{}, ErrMetadataDiscoveryUnsupported
	}
	now := time.Now().UTC()
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET outbound_enabled = ?,
		include_drafts = ?, include_fingerprints = ?, auto_gallery_pull = ?, refresh_interval_hours = ?, content_profile = ?,
		updated_at = ? WHERE id = ?`), params.OutboundEnabled, params.IncludeDrafts, params.IncludeFingerprints,
		params.AutoGalleryPull, params.RefreshIntervalHours, params.ContentProfile, formatTime(now), id); err != nil {
		return MetadataProvider{}, fmt.Errorf("update metadata provider policy: %w", err)
	}
	capabilities := provider.Capabilities()
	if params.OutboundEnabled && capabilities.RefreshBackfill {
		if err := database.queueMetadataRefreshBackfillTx(ctx, tx, id, provider.LibraryID, now); err != nil {
			return MetadataProvider{}, err
		}
	} else if params.OutboundEnabled && capabilities.LinkedSceneEnrolment {
		if err := database.enrollTimestampTradeLibraryTx(ctx, tx, id, provider.LibraryID, now); err != nil {
			return MetadataProvider{}, err
		}
	} else if !params.OutboundEnabled {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_targets
			WHERE provider_id=? AND purpose<>'discovery'`), id); err != nil {
			return MetadataProvider{}, fmt.Errorf("disable metadata refresh targets: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_backfills WHERE provider_id=?`), id); err != nil {
			return MetadataProvider{}, fmt.Errorf("disable metadata refresh enrollment: %w", err)
		}
	}
	// Enabling searches existing scenes only when the operator asked;
	// otherwise the scanner enrolls new scenes and the Search
	// existing scenes action covers the rest.
	if params.SearchExisting {
		if _, err := database.queueMetadataDiscoveryBackfillTx(ctx, tx, id, provider.LibraryID, now); err != nil {
			return MetadataProvider{}, err
		}
	} else if !params.OutboundEnabled {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_refresh_targets WHERE provider_id=?`), id); err != nil {
			return MetadataProvider{}, fmt.Errorf("disable metadata discovery targets: %w", err)
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM metadata_provider_discovery_backfills
			WHERE provider_id=?`), id); err != nil {
			return MetadataProvider{}, fmt.Errorf("disable metadata discovery enrollment: %w", err)
		}
	}
	detail, _ := json.Marshal(map[string]any{"outboundEnabled": params.OutboundEnabled,
		"includeDrafts": params.IncludeDrafts, "includeFingerprints": params.IncludeFingerprints,
		"autoGalleryPull": params.AutoGalleryPull, "refreshIntervalHours": params.RefreshIntervalHours,
		"retentionPolicy": "permanent", "contentProfile": params.ContentProfile,
		"searchExisting": params.SearchExisting})
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: id,
		LibraryID: provider.LibraryID, Action: MetadataProviderPolicyUpdated, Actor: actor,
		DetailJSON: detail, OccurredAt: now}); err != nil {
		return MetadataProvider{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetadataProvider{}, fmt.Errorf("commit metadata provider policy update: %w", err)
	}
	provider.OutboundEnabled, provider.IncludeDrafts, provider.IncludeFingerprints = params.OutboundEnabled,
		params.IncludeDrafts, params.IncludeFingerprints
	provider.AutoGalleryPull, provider.ContentProfile = params.AutoGalleryPull, params.ContentProfile
	provider.RefreshIntervalHours = params.RefreshIntervalHours
	provider.UpdatedAt = now
	return provider, nil
}

func normalizeMetadataProvider(params CreateMetadataProviderParams) (MetadataProvider, error) {
	timeout := params.Timeout
	if timeout == 0 {
		timeout = 5 * time.Second
	}
	maxBytes := params.MaxResultBytes
	if maxBytes == 0 {
		maxBytes = 64 << 10
	}
	adapter := strings.TrimSpace(params.Adapter)
	if adapter == "" {
		adapter = MetadataProviderAdapterCustomJSON
	}
	if replacement, retired := retiredMetadataAdapterPlugins[adapter]; retired {
		if pluginID := strings.TrimSpace(params.PluginID); pluginID != "" && pluginID != replacement {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		adapter, params.PluginID = MetadataProviderAdapterPlugin, replacement
	}
	profile := strings.TrimSpace(params.ContentProfile)
	if profile == "" {
		profile = MetadataContentProfileUnspecified
	}
	requestBudget := params.RequestBudget
	if requestBudget == 0 {
		requestBudget = 25
	}
	refreshIntervalHours := params.RefreshIntervalHours
	if refreshIntervalHours == 0 {
		refreshIntervalHours = 24
	}
	key, name, version := strings.TrimSpace(params.Key), strings.TrimSpace(params.Name), strings.TrimSpace(params.Version)
	pluginID := strings.TrimSpace(params.PluginID)
	if (adapter == MetadataProviderAdapterPlugin) != (pluginID != "") ||
		(pluginID != "" && (len(pluginID) > 160 || !metadataPluginIDPattern.MatchString(pluginID))) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	endpoint, secretReference := strings.TrimSpace(params.Endpoint), strings.TrimSpace(params.SecretReference)
	fields := make([]string, 0, len(params.AllowedFields))
	seen := map[string]struct{}{}
	for _, field := range params.AllowedFields {
		field = strings.TrimSpace(field)
		if field == "" || len(field) > 80 {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		if _, duplicate := seen[field]; duplicate {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		seen[field] = struct{}{}
		fields = append(fields, field)
	}
	sort.Strings(fields)
	imageHosts := make([]string, 0, len(params.ImageHosts))
	seenHosts := map[string]struct{}{}
	for _, host := range params.ImageHosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" || len(host) > 253 || strings.ContainsAny(host, "/:@?#") {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		if _, duplicate := seenHosts[host]; duplicate {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
		seenHosts[host] = struct{}{}
		imageHosts = append(imageHosts, host)
	}
	sort.Strings(imageHosts)
	if strings.TrimSpace(params.LibraryID) == "" || key == "" || len(key) > 120 || name == "" || len(name) > 240 ||
		version == "" || len(version) > 80 || len(endpoint) > 2048 || len(secretReference) > 191 || len(fields) == 0 ||
		len(fields) > 100 || len(imageHosts) > 50 || timeout < 100*time.Millisecond || timeout > 30*time.Second || params.MaxRetries < 0 ||
		params.MaxRetries > 3 || maxBytes < 1024 || maxBytes > 1<<20 || !validMetadataProviderAdapter(adapter) ||
		!validMetadataContentProfile(profile) || requestBudget < 1 || requestBudget > 500 ||
		refreshIntervalHours < 6 || refreshIntervalHours > 720 ||
		(metadataProviderCapabilities(adapter, pluginID).GeneralContentOnly &&
			(profile != MetadataContentProfileGeneral || params.TermsAcceptedAt == nil)) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if !metadataAdapterFieldsValid(metadataClaimAdapter(adapter, pluginID), fields, false) {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	connection, valid := normalizedMetadataConnection(params.Connection, adapter)
	if !valid {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	if endpoint != "" {
		parsed, err := url.Parse(endpoint)
		if err != nil || (parsed.Scheme != "https" && !(connection.LocalNetwork() && parsed.Scheme == "http")) ||
			parsed.Host == "" || parsed.User != nil || parsed.Fragment != "" {
			return MetadataProvider{}, ErrMetadataProviderInvalid
		}
	}
	refreshPolicy := strings.TrimSpace(params.RefreshPolicy)
	if refreshPolicy == "" {
		refreshPolicy = MetadataRefreshPolicyFull
	} else if refreshPolicy != MetadataRefreshPolicyFull && refreshPolicy != MetadataRefreshPolicyOnInterest {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	approvals, valid := metadataHostApprovals(params.HostApprovals, endpoint, imageHosts)
	if !valid {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	return MetadataProvider{LibraryID: params.LibraryID, Key: key, Name: name, Version: version,
		Endpoint: endpoint, SecretReference: secretReference, AllowedFields: fields, HostApprovals: approvals,
		Adapter: adapter, PluginID: pluginID, ContentProfile: profile, RequestBudget: requestBudget, TermsAcceptedAt: params.TermsAcceptedAt,
		RefreshIntervalHours: refreshIntervalHours,
		RefreshPolicy:        refreshPolicy,
		ImageHosts:           imageHosts,
		Connection:           connection,
		OutboundEnabled:      params.OutboundEnabled, IncludeDrafts: params.IncludeDrafts,
		IncludeFingerprints: params.IncludeFingerprints, Timeout: timeout,
		AutoGalleryPull: false, MaxRetries: params.MaxRetries, MaxResultBytes: maxBytes}, nil
}

func metadataAdapterFieldsValid(adapter string, fields []string, autoGallery bool) bool {
	allowed := make(map[string]struct{}, len(fields))
	for _, field := range fields {
		allowed[field] = struct{}{}
	}
	has := func(field string) bool { _, ok := allowed[field]; return ok }
	switch adapter {
	case MetadataProviderAdapterStashBox:
		return has("external_alias") && (!autoGallery || has("performer_image_set") || has("studio_image_set") || has("scene_image_set"))
	case MetadataProviderAdapterTMDB:
		return has("external_alias") && (!autoGallery || has("scene_image_set") || has("tmdb_people_artwork"))
	case MetadataProviderAdapterPerformerGallery:
		return has("performer_image_set")
	case MetadataProviderAdapterMarkerFeed, metadataClaimsTPDBMarkers, metadataClaimsTimestampTrade:
		return has("marker_set")
	default:
		return true
	}
}

// retiredMetadataAdapterPlugins maps each retired built-in adapter to the
// first-party plugin that replaced it.
var retiredMetadataAdapterPlugins = map[string]string{
	metadataClaimsTimestampTrade:    MetadataTimestampTradePluginID,
	metadataClaimsTPDBMarkers:       MetadataThePornDBPluginID,
	MetadataProviderAdapterTMDB:     MetadataTMDBPluginID,
	MetadataProviderAdapterStashBox: MetadataStashBoxPluginID,
}

// metadataClaimAdapter names the adapter whose Core claim semantics a
// provider has. A first-party plugin that replaced a built-in adapter keeps
// that adapter's semantics; any other provider has its own adapter's.
func metadataClaimAdapter(adapter, pluginID string) string {
	if adapter == MetadataProviderAdapterPlugin {
		for retired, replacement := range retiredMetadataAdapterPlugins {
			if pluginID == replacement {
				return retired
			}
		}
	}
	return adapter
}

// MetadataProviderCapabilities declares a provider's quirks: the
// provider-specific steps a metadata run takes and the provider-specific
// enrollment, interest, identity and gallery rules storage applies. It is
// declared only in metadataPluginCapabilities and metadataAdapterCapabilities,
// keyed by plugin ID and adapter, so a provider quirk is found by its
// capability name rather than by adapter, plugin-ID or key literals. Plugins
// don't declare these themselves.
type MetadataProviderCapabilities struct {
	// SceneMatchHints: an unidentified scene is searched with filename,
	// studio and path StashDB ID hints (stash-box).
	SceneMatchHints bool
	// SceneOnly: the provider fetches only for scenes (timestamp.trade,
	// JavDB).
	SceneOnly bool
	// GeneralContentOnly: the provider is configured and invoked only with
	// the general content profile and accepted terms (TMDB).
	GeneralContentOnly bool
	// GalleryImport: the provider's image sets become Core galleries
	// (performer_gallery feeds, stash-box, website plugins, JavDB).
	GalleryImport bool
	// WebsiteGalleries: a performer profile lists galleries that Core walks
	// and fetches itself, and a gallery backfill covers only performers that
	// already have the provider's alias (website plugins).
	WebsiteGalleries bool
	// RequiredAttribution is the notice the provider's terms require Core to
	// show; empty means Core names the provider (see Attribution).
	RequiredAttribution string
	// RefreshBackfill: enabling outbound access, and a library metadata
	// refresh, enroll the library's performers and studios for refresh
	// (stash-box, performer_gallery feeds).
	RefreshBackfill bool
	// SceneDiscovery: the provider searches for scenes it has not identified
	// (stash-box, TMDB), whatever its key. The scanner enrolls each new scene
	// for a one-shot discovery search. The library's existing scenes without
	// the provider's alias are enrolled only on an operator's request:
	// enabling or connecting with searchExisting, the Search existing scenes
	// action, or a library metadata refresh.
	SceneDiscovery bool
	// GalleryBackfill: a library performer gallery refresh enrolls the
	// library's performers for a gallery pull (performer_gallery feeds,
	// stash-box, website plugins).
	GalleryBackfill bool
	// LinkedSceneEnrolment: the provider pulls for scenes that have a
	// stash-box ID, so enabling it enrolls every such scene and a scene that
	// gains one is enrolled then (timestamp.trade).
	LinkedSceneEnrolment bool
	// SceneInterest: playback queues an interest refresh of the scene; a
	// performer page never queues one for the performer (JavDB).
	SceneInterest bool
	// DistinctIdentity: the provider's names are display labels, so a
	// performer or studio it names is never linked to another by name
	// (JavDB).
	DistinctIdentity bool
	// PhotoSetGalleries: every gallery the provider imports is a library
	// photo set rather than artwork (performer_gallery feeds).
	PhotoSetGalleries bool
	// PhotoAlbums: a gallery whose identity names a linked photo album is a
	// library photo set; the provider's other image sets are artwork
	// (Babepedia).
	PhotoAlbums bool
	// PortraitArtwork: the provider's performer image set is the performer's
	// portraits, artwork and never a gallery (stash-box). A set
	// the provider classifies as a photo set stays a gallery.
	PortraitArtwork bool
	// RecordPages: the provider serves a web page for each of its performer,
	// studio and tag records beside its GraphQL endpoint (stash-box); see
	// RecordPageURL.
	RecordPages bool
}

// metadataPluginCapabilities declares, by plugin ID, the capabilities of a
// provider the plugin adapter runs. An unlisted plugin has none.
var metadataPluginCapabilities = map[string]MetadataProviderCapabilities{
	MetadataStashBoxPluginID: {SceneMatchHints: true, GalleryImport: true, RefreshBackfill: true,
		SceneDiscovery: true, GalleryBackfill: true, RecordPages: true, PortraitArtwork: true},
	MetadataTMDBPluginID: {GeneralContentOnly: true, SceneDiscovery: true, GalleryImport: true, PortraitArtwork: true,
		RequiredAttribution: tmdbAttribution},
	MetadataTimestampTradePluginID: {SceneOnly: true, LinkedSceneEnrolment: true},
	MetadataJavDBPluginID:          {SceneOnly: true, GalleryImport: true, SceneInterest: true, DistinctIdentity: true},
	MetadataOMDbPluginID:           {GeneralContentOnly: true, RequiredAttribution: omdbAttribution},
	MetadataBabepediaPluginID: {GalleryImport: true, WebsiteGalleries: true, GalleryBackfill: true,
		PhotoAlbums: true},
	MetadataBoobpediaPluginID: {GalleryImport: true, WebsiteGalleries: true, GalleryBackfill: true},
}

// metadataAdapterCapabilities declares, by adapter, the capabilities of a
// built-in provider. A retired built-in adapter instead has the capabilities
// of the plugin that replaced it (retiredMetadataAdapterPlugins).
var metadataAdapterCapabilities = map[string]MetadataProviderCapabilities{
	MetadataProviderAdapterPerformerGallery: {GalleryImport: true, RefreshBackfill: true, GalleryBackfill: true,
		PhotoSetGalleries: true},
}

// tmdbAttribution is the notice TMDB's API terms require.
const tmdbAttribution = "This product uses the TMDB API but is not endorsed or certified by TMDB."

// omdbAttribution is the notice OMDb's API terms require.
const omdbAttribution = "Metadata provided by OMDb (https://www.omdbapi.com/)."

func metadataProviderCapabilities(adapter, pluginID string) MetadataProviderCapabilities {
	if adapter == MetadataProviderAdapterPlugin {
		return metadataPluginCapabilities[pluginID]
	}
	if replacement, retired := retiredMetadataAdapterPlugins[adapter]; retired {
		return metadataPluginCapabilities[replacement]
	}
	return metadataAdapterCapabilities[adapter]
}

// metadataCapabilitySQL is the SQL predicate, over the provider row aliased
// as table, that holds exactly for providers whose declared capabilities
// satisfy has. It lets a single statement select by capability, so a write
// stays one atomic statement. Only declared adapter and plugin IDs enter the
// SQL, as bound arguments.
func metadataCapabilitySQL(table string, has func(MetadataProviderCapabilities) bool) (string, []any) {
	adapters, pluginIDs := []string{}, []string{}
	for adapter, capabilities := range metadataAdapterCapabilities {
		if has(capabilities) {
			adapters = append(adapters, adapter)
		}
	}
	for adapter, replacement := range retiredMetadataAdapterPlugins {
		if has(metadataPluginCapabilities[replacement]) {
			adapters = append(adapters, adapter)
		}
	}
	for pluginID, capabilities := range metadataPluginCapabilities {
		if has(capabilities) {
			pluginIDs = append(pluginIDs, pluginID)
		}
	}
	sort.Strings(adapters)
	sort.Strings(pluginIDs)
	predicates, arguments := []string{}, []any{}
	if len(adapters) > 0 {
		predicates = append(predicates, table+`.adapter_kind IN (`+sqlPlaceholders(len(adapters))+`)`)
		for _, adapter := range adapters {
			arguments = append(arguments, adapter)
		}
	}
	if len(pluginIDs) > 0 {
		predicates = append(predicates, `(`+table+`.adapter_kind=? AND `+table+`.plugin_id IN (`+
			sqlPlaceholders(len(pluginIDs))+`))`)
		arguments = append(arguments, MetadataProviderAdapterPlugin)
		for _, pluginID := range pluginIDs {
			arguments = append(arguments, pluginID)
		}
	}
	if len(predicates) == 0 {
		return `1=0`, nil
	}
	return `(` + strings.Join(predicates, ` OR `) + `)`, arguments
}

func sqlPlaceholders(count int) string {
	return strings.TrimSuffix(strings.Repeat("?,", count), ",")
}

// Capabilities declares the provider-specific run steps the provider takes.
func (provider MetadataProvider) Capabilities() MetadataProviderCapabilities {
	return metadataProviderCapabilities(provider.Adapter, provider.PluginID)
}

// ImportsProviderGalleries reports whether the provider's image sets become
// Core galleries (capability GalleryImport).
func (provider MetadataProvider) ImportsProviderGalleries() bool {
	return provider.Capabilities().GalleryImport
}

// Attribution is the credit shown with the provider's metadata: the notice
// its terms require, or else its name.
func (provider MetadataProvider) Attribution() string {
	if notice := provider.Capabilities().RequiredAttribution; notice != "" {
		return notice
	}
	return "Metadata supplied by " + provider.Name + "."
}

// IsWebsitePlugin reports a provider backed by a website plugin (capability
// WebsiteGalleries).
func (provider MetadataProvider) IsWebsitePlugin() bool {
	return provider.Capabilities().WebsiteGalleries
}

func (provider MetadataProvider) claimAdapter() string {
	return metadataClaimAdapter(provider.Adapter, provider.PluginID)
}

// ClaimAdapter names the adapter whose Core claim semantics (matching,
// review, gallery, eligibility) the provider has, whether a built-in adapter
// or a first-party plugin fetches for it.
func (provider MetadataProvider) ClaimAdapter() string {
	return provider.claimAdapter()
}

func validMetadataProviderAdapter(value string) bool {
	switch value {
	case MetadataProviderAdapterCustomJSON, MetadataProviderAdapterPerformerGallery, MetadataProviderAdapterMarkerFeed,
		MetadataProviderAdapterPlugin:
		return true
	default:
		return false
	}
}

func validMetadataContentProfile(value string) bool {
	return value == MetadataContentProfileUnspecified || value == MetadataContentProfileGeneral ||
		value == MetadataContentProfileAdult
}

func (database *Database) GetMetadataProvider(ctx context.Context, id string) (MetadataProvider, error) {
	return database.scanMetadataProvider(database.sql.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), id))
}

func (database *Database) ListMetadataProviders(ctx context.Context, libraryID string) ([]MetadataProvider, error) {
	if strings.TrimSpace(libraryID) == "" {
		return nil, ErrMetadataProviderInvalid
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, library_id, provider_key, name,
		provider_version, endpoint, secret_reference, allowed_fields_json, enabled, outbound_enabled,
		include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes, created_at, updated_at,
		adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours, terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json
		FROM metadata_providers WHERE library_id = ? ORDER BY provider_key, id LIMIT 200`), libraryID)
	if err != nil {
		return nil, fmt.Errorf("list metadata providers: %w", err)
	}
	defer rows.Close()
	providers := []MetadataProvider{}
	for rows.Next() {
		provider, scanErr := database.scanMetadataProvider(rows)
		if scanErr != nil {
			return nil, scanErr
		}
		providers = append(providers, provider)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate metadata providers: %w", err)
	}
	return providers, nil
}

func (database *Database) scanMetadataProvider(row rowScanner) (MetadataProvider, error) {
	var provider MetadataProvider
	var allowed, created, updated string
	var timeoutMS int64
	var termsAccepted, holdUntil, connection sql.NullString
	var imageHosts, approvedHosts string
	if err := row.Scan(&provider.ID, &provider.LibraryID, &provider.Key, &provider.Name, &provider.Version,
		&provider.Endpoint, &provider.SecretReference, &allowed, &provider.Enabled, &provider.OutboundEnabled,
		&provider.IncludeDrafts, &provider.IncludeFingerprints, &timeoutMS, &provider.MaxRetries,
		&provider.MaxResultBytes, &created, &updated, &provider.Adapter, &provider.ContentProfile,
		&provider.RequestBudget, &provider.AutoGalleryPull, &provider.RefreshIntervalHours, &termsAccepted, &imageHosts,
		&provider.PluginID, &approvedHosts, &provider.RefreshPolicy, &holdUntil, &connection); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return MetadataProvider{}, ErrMetadataProviderNotFound
		}
		return MetadataProvider{}, fmt.Errorf("scan metadata provider: %w", err)
	}
	if err := json.Unmarshal([]byte(allowed), &provider.AllowedFields); err != nil {
		return MetadataProvider{}, fmt.Errorf("decode metadata provider permissions: %w", err)
	}
	if err := json.Unmarshal([]byte(imageHosts), &provider.ImageHosts); err != nil {
		return MetadataProvider{}, fmt.Errorf("decode metadata provider image hosts: %w", err)
	}
	if err := json.Unmarshal([]byte(approvedHosts), &provider.HostApprovals); err != nil {
		return MetadataProvider{}, fmt.Errorf("decode metadata provider host approvals: %w", err)
	}
	if connection.Valid && connection.String != "" {
		if err := json.Unmarshal([]byte(connection.String), &provider.Connection); err != nil {
			return MetadataProvider{}, fmt.Errorf("decode metadata provider connection settings: %w", err)
		}
	}
	var err error
	if provider.CreatedAt, err = parseTime(created); err != nil {
		return MetadataProvider{}, fmt.Errorf("parse metadata provider created time: %w", err)
	}
	if provider.UpdatedAt, err = parseTime(updated); err != nil {
		return MetadataProvider{}, fmt.Errorf("parse metadata provider updated time: %w", err)
	}
	if termsAccepted.Valid {
		parsed, parseErr := parseTime(termsAccepted.String)
		if parseErr != nil {
			return MetadataProvider{}, fmt.Errorf("parse metadata provider terms acceptance: %w", parseErr)
		}
		provider.TermsAcceptedAt = &parsed
	}
	if holdUntil.Valid && holdUntil.String != "" {
		parsed, parseErr := parseTime(holdUntil.String)
		if parseErr != nil {
			return MetadataProvider{}, fmt.Errorf("parse metadata provider hold: %w", parseErr)
		}
		provider.HoldUntil = &parsed
	}
	provider.Timeout = time.Duration(timeoutMS) * time.Millisecond
	return provider, nil
}

func (database *Database) AccumulateMetadataClaims(ctx context.Context, providerID, entityID string, values []ProviderMetadataClaim) ([]MetadataClaim, error) {
	if len(values) == 0 || len(values) > 500 {
		return nil, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin metadata claim accumulation: %w", err)
	}
	var finishIdentityApply func()
	defer func() {
		_ = tx.Rollback()
		if finishIdentityApply != nil {
			finishIdentityApply()
		}
	}()
	provider, err := database.scanMetadataProvider(tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), providerID))
	if err != nil {
		return nil, err
	}
	if !provider.Enabled {
		return nil, ErrMetadataProviderInvalid
	}
	entity, err := database.getCatalogEntityTx(ctx, tx, entityID)
	if err != nil {
		return nil, err
	}
	if entity.LibraryID != provider.LibraryID {
		return nil, ErrMetadataClaimInvalid
	}
	// An external_alias can collide with another entity, which re-points
	// links and records an entity_merge item. Take the library's
	// identity lock before any claim or alias write, in the order a Match
	// Review decision takes it (library, then candidates and entities), so an
	// apply never holds a lock on the entity while it waits for the library.
	for _, value := range values {
		if value.Field == "external_alias" {
			finishIdentityApply = database.metadataApplyActivity.begin(entity.LibraryID)
			if err := database.lockLibraryIdentitiesTx(ctx, tx, entity.LibraryID); err != nil {
				return nil, err
			}
			// Read the entity again under the lock: a merge may have taken it away meanwhile.
			if entity, err = database.getCatalogEntityTx(ctx, tx, entityID); err != nil {
				return nil, err
			}
			break
		}
	}
	allowed := make(map[string]struct{}, len(provider.AllowedFields))
	for _, field := range provider.AllowedFields {
		allowed[field] = struct{}{}
	}
	created := time.Now().UTC()
	claims := make([]MetadataClaim, 0, len(values))
	inserted := 0
	for _, value := range values {
		if _, ok := allowed[value.Field]; !ok || !validProviderClaim(value) {
			return nil, ErrMetadataClaimInvalid
		}
		if value.Field == "external_alias" {
			var alias struct{ Namespace, ExternalID string }
			if err := json.Unmarshal(value.ValueJSON, &alias); err != nil || alias.Namespace != provider.IdentityNamespace(string(entity.Kind)) ||
				strings.TrimSpace(alias.ExternalID) == "" || len(alias.ExternalID) > 191 {
				return nil, ErrMetadataClaimInvalid
			}
			if provider.IsTMDBPerson(string(entity.Kind)) {
				// A refresh can only describe a linked person. Recheck ownership
				// under the library lock in case a reviewer unlinked or moved it.
				var linked bool
				if !ValidTMDBPersonID(alias.ExternalID) {
					return nil, ErrMetadataClaimInvalid
				}
				if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS(SELECT 1 FROM catalog_entity_aliases
					WHERE library_id=? AND namespace=? AND external_id=? AND entity_id=? AND retired_into='')`), entity.LibraryID, alias.Namespace, alias.ExternalID, entity.ID).Scan(&linked); err != nil {
					return nil, err
				}
				if !linked {
					return nil, ErrMetadataMatchOwned
				}
			} else if err := database.accumulateEntityProviderAliasTx(ctx, tx, provider, entity, values, value,
				alias.ExternalID, created); err != nil {
				return nil, err
			}
		}
		existing, existingErr := scanMetadataClaim(tx.QueryRowContext(ctx, database.bind(`SELECT id,entity_id,field_name,
			value_json,provider,provider_version,evidence_json,confidence,authority,observed_at,created_at
			FROM relational_metadata_claims WHERE entity_id=? AND field_name=? AND provider=? AND provider_version=?
			AND value_json=? AND evidence_json=? ORDER BY observed_at DESC,id ASC LIMIT 1`), entityID, value.Field,
			provider.Key, provider.Version, string(value.ValueJSON), string(value.EvidenceJSON)))
		if existingErr == nil {
			claims = append(claims, existing)
			continue
		}
		if !errors.Is(existingErr, sql.ErrNoRows) {
			return nil, existingErr
		}
		id, idErr := newUUIDv7()
		if idErr != nil {
			return nil, idErr
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO relational_metadata_claims
			(id, entity_id, field_name, value_json, provider, provider_version, evidence_json,
			confidence, authority, observed_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			id, entityID, value.Field, string(value.ValueJSON), provider.Key, provider.Version,
			string(value.EvidenceJSON), value.Confidence, value.Authority, formatTime(value.ObservedAt), formatTime(created)); err != nil {
			return nil, fmt.Errorf("accumulate metadata claim: %w", err)
		}
		if err := database.recordClaimAKAKeysTx(ctx, tx, id, value.Field, string(value.ValueJSON)); err != nil {
			return nil, err
		}
		claims = append(claims, MetadataClaim{ID: id, EntityID: entityID, Field: value.Field, Provider: provider.Key,
			ProviderVersion: provider.Version, ValueJSON: append(json.RawMessage(nil), value.ValueJSON...),
			EvidenceJSON: append(json.RawMessage(nil), value.EvidenceJSON...), Confidence: value.Confidence,
			Authority: value.Authority, ObservedAt: value.ObservedAt.UTC(), CreatedAt: created})
		inserted++
	}
	if err := database.applyProviderStudioParentTx(ctx, tx, provider, entity, values, created); err != nil {
		return nil, err
	}
	// The provider's own word may retire one of the entity's IDs.
	for _, value := range values {
		if value.Field == "external_alias" || strings.Contains(string(value.EvidenceJSON), "mergedIntoId") {
			if err := database.markRetiredProviderIDsTx(ctx, tx, entity.ID); err != nil {
				return nil, err
			}
			break
		}
	}
	// New claims can name new aliases, links or redirects: check the performer's identity
	// across providers after this commits.
	if entity.Kind == CatalogEntityPerformer && inserted > 0 {
		if err := database.queuePerformerIdentityChecksTx(ctx, tx, created, entity.ID); err != nil {
			return nil, err
		}
	}
	detail, _ := json.Marshal(map[string]any{"claimCount": inserted, "deduplicatedCount": len(claims) - inserted})
	if inserted > 0 {
		if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: provider.ID,
			LibraryID: provider.LibraryID, Action: MetadataProviderClaimsAccumulated, Actor: "system",
			EntityID: entityID, DetailJSON: detail, OccurredAt: created}); err != nil {
			return nil, err
		}
		if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata", json.RawMessage(`{"operation":"claims_accumulated"}`)); err != nil {
			return nil, err
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit metadata claim accumulation: %w", err)
	}
	return claims, nil
}

func (database *Database) AccumulateSceneMetadataClaims(ctx context.Context, providerID, sceneID string,
	values []ProviderMetadataClaim) error {
	if len(values) == 0 || len(values) > 500 {
		return ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scene metadata claim accumulation: %w", err)
	}
	var finishIdentityApply func()
	defer func() {
		_ = tx.Rollback()
		if finishIdentityApply != nil {
			finishIdentityApply()
		}
	}()
	provider, err := database.scanMetadataProvider(tx.QueryRowContext(ctx, database.bind(`SELECT id, library_id,
		provider_key, name, provider_version, endpoint, secret_reference, allowed_fields_json, enabled,
		outbound_enabled, include_drafts, include_fingerprints, timeout_ms, max_retries, max_result_bytes,
		created_at, updated_at, adapter_kind, content_profile, request_budget, auto_gallery_pull, refresh_interval_hours,
		terms_accepted_at, image_hosts_json, plugin_id, approved_hosts_json, refresh_policy, hold_until, connection_settings_json FROM metadata_providers WHERE id = ?`), providerID))
	if err != nil {
		return err
	}
	var libraryID string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM scenes WHERE id = ?`), sceneID).Scan(&libraryID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrSceneNotFound
		}
		return fmt.Errorf("find scene metadata target: %w", err)
	}
	if !provider.Enabled || libraryID != provider.LibraryID {
		return ErrMetadataClaimInvalid
	}
	// Take the library's identity lock before any claim write, in the order a
	// review takes it (library, then candidates). Claims that link entities or
	// combine scenes touch Match Review's linking items, and every apply
	// republishes the scene's title: with the lock, the background title pass
	// and concurrent applies to the scene each see the others' committed
	// claims, so neither publishes a stale title over a newer one.
	finishIdentityApply = database.metadataApplyActivity.begin(libraryID)
	if err := database.lockLibraryIdentitiesTx(ctx, tx, libraryID); err != nil {
		return err
	}
	// A queued job or run request can still name a scene that has since been
	// combined into another. Write to the scene it now is, so the claims,
	// markers, links and title all land on one scene; combines happen under
	// the lock just taken, so the answer cannot change before the commit.
	if sceneID, err = database.canonicalSceneIDTx(ctx, tx, sceneID); err != nil {
		return err
	}
	if provider.RequiresFilm() {
		if err := database.requireFilmTx(ctx, tx, sceneID); err != nil {
			return err
		}
	}
	if eventID, _ := ctx.Value(sceneMatchTransferRefreshContextKey{}).(string); eventID != "" {
		active, err := database.sceneMatchTransferRefreshActive(ctx, tx, providerID, sceneID, eventID)
		if err != nil {
			return err
		}
		if !active {
			return ErrMetadataMatchStale
		}
	}
	allowed := make(map[string]struct{}, len(provider.AllowedFields))
	for _, field := range provider.AllowedFields {
		allowed[field] = struct{}{}
	}
	now := time.Now().UTC()
	// Store every claim of the apply before any external alias is attached.
	// An alias can combine this scene into another: the combine moves the
	// stored claims, publishes the canonical scene's title from all of them,
	// and then touches that scene, after which no title is published to it.
	// A claim stored after the combine, such as a title that follows the
	// alias in the apply, would never count.
	digests := make([]string, len(values))
	aliases := make([]struct{ Namespace, ExternalID string }, len(values))
	hasTags := false
	for index, value := range values {
		hasTags = hasTags || value.Field == "tags"
		if _, ok := allowed[value.Field]; !ok || !validProviderClaim(value) {
			return ErrMetadataClaimInvalid
		}
		if value.Field == "external_alias" {
			alias := &aliases[index]
			if err := json.Unmarshal(value.ValueJSON, alias); err != nil || alias.Namespace != provider.Key ||
				strings.TrimSpace(alias.ExternalID) == "" || len(alias.ExternalID) > 191 {
				return ErrMetadataClaimInvalid
			}
		}
		id, idErr := newUUIDv7()
		if idErr != nil {
			return idErr
		}
		claimDigest := sha256.New()
		_, _ = claimDigest.Write(value.ValueJSON)
		_, _ = claimDigest.Write([]byte{0})
		_, _ = claimDigest.Write(value.EvidenceJSON)
		digests[index] = fmt.Sprintf("%x", claimDigest.Sum(nil))
		statement := `INSERT INTO scene_provider_metadata_claims
			(id, scene_id, provider_id, field_name, value_json, evidence_json, evidence_digest,
			confidence, authority, observed_at, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (scene_id,provider_id,field_name,evidence_digest) DO UPDATE SET
			confidence=excluded.confidence,authority=excluded.authority,observed_at=excluded.observed_at
			WHERE ` + newerObservationSQL("excluded.observed_at", "scene_provider_metadata_claims.observed_at")
		if _, err := tx.ExecContext(ctx, database.bind(statement),
			id, sceneID, providerID, value.Field, string(value.ValueJSON), string(value.EvidenceJSON), digests[index],
			value.Confidence, value.Authority, formatTime(value.ObservedAt), formatTime(now)); err != nil {
			return fmt.Errorf("accumulate scene metadata claim: %w", err)
		}
	}
	for index, value := range values {
		if value.Field == "external_alias" {
			alias := aliases[index]
			mode := sceneAliasDirect
			if provider.RequiresFilm() {
				mode = sceneAliasTitleLookup
				if value.FilmLookupID == alias.ExternalID {
					mode = sceneAliasKnownFilm
				}
			}
			sceneID, err = database.attachSceneIdentityWithTimeTx(ctx, tx, alias.Namespace, alias.ExternalID, sceneID, now, mode)
			if err != nil {
				return fmt.Errorf("attach provider scene alias: %w", err)
			}
		}
	}
	// The same apply can establish the movie link or combine the film.
	// Recheck that the tag destination is still a film linked by this provider.
	if hasTags && provider.claimAdapter() == MetadataProviderAdapterTMDB {
		var linked bool
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT EXISTS(SELECT 1 FROM scene_external_aliases a
			JOIN scenes scene ON scene.id=a.scene_id AND scene.library_id=a.library_id
			WHERE a.library_id=? AND a.scene_id=? AND a.namespace=? AND `+sceneContentTypeSQL+`='film')`),
			libraryID, sceneID, provider.Key).Scan(&linked); err != nil {
			return fmt.Errorf("check TMDB film tag identity: %w", err)
		}
		if !linked {
			return ErrMetadataClaimInvalid
		}
	}
	// Marker sets apply to the scene the claims now belong to.
	for index, value := range values {
		if value.Field != "marker_set" {
			continue
		}
		// An upsert may retain a prior claim identity. Marker provenance must
		// reference that persisted row, never the unused candidate UUID.
		var id string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT id FROM scene_provider_metadata_claims
			WHERE scene_id=? AND provider_id=? AND field_name=? AND evidence_digest=?`),
			sceneID, providerID, value.Field, digests[index]).Scan(&id); err != nil {
			return err
		}
		if err := database.accumulateProviderMarkerSetTx(ctx, tx, provider, sceneID, id, value.ValueJSON,
			value.EvidenceJSON, value.TitleLanguage, value.ObservedAt, now); err != nil {
			return err
		}
	}
	identityResult, err := database.reconcileSceneProviderIdentitiesTx(ctx, tx, provider, sceneID, libraryID, values, digests, now)
	if err != nil {
		return err
	}
	// Resolve the incoming cast's identities first, so the latest evidence can
	// distinguish a newly identified StashDB performer from the retained one.
	if err := database.revalidatePerformerSuppressionsTx(ctx, tx, libraryID, `scene_id = ?`, sceneID); err != nil {
		return err
	}
	if provider.OutboundEnabled && provider.claimAdapter() == MetadataProviderAdapterStashBox {
		if err := database.enrollMatchedSceneEntitiesTx(ctx, tx, provider, sceneID, now); err != nil {
			return err
		}
	}
	if err := database.enrollTimestampTradeSceneTx(ctx, tx, libraryID, sceneID, now); err != nil {
		return err
	}
	if err := database.fillTimestampTradeMarkersIfSceneEmptyTx(ctx, tx, provider, sceneID, now); err != nil {
		return err
	}
	if err := database.applyTimestampTradeSceneLinksTx(ctx, tx, provider, libraryID, sceneID, values, now); err != nil {
		return err
	}
	if _, err := database.reconcileSceneProviderTitleTx(ctx, tx, sceneID); err != nil {
		return err
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: provider.ID,
		LibraryID: provider.LibraryID, Action: MetadataProviderClaimsAccumulated, Actor: "system", EntityID: sceneID,
		DetailJSON: mustMetadataJSON(map[string]any{"claimCount": len(values), "identitiesCreated": identityResult.created,
			"relationshipsAdded": identityResult.linked, "identityConflicts": identityResult.conflicts,
			"identityReviews": identityResult.reviews, "removedLinksSkipped": identityResult.removed}),
		OccurredAt: now}); err != nil {
		return err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata", json.RawMessage(`{"operation":"scene_claims_accumulated"}`)); err != nil {
		return err
	}
	if identityResult.created > 0 || identityResult.linked > 0 {
		if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.relationships",
			json.RawMessage(`{"operation":"provider_identity_reconciled"}`)); err != nil {
			return err
		}
		// A new or newly linked performer may now share this scene with another provider's record
		// of the same person: check the scene's performers after this commits.
		if err := database.queueScenePerformerIdentityChecksTx(ctx, tx, sceneID, now); err != nil {
			return err
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit scene metadata claim accumulation: %w", err)
	}
	return nil
}

type sceneProviderIdentity struct {
	kind       CatalogEntityKind
	namespace  string
	externalID string
	// sceneID is the scene a scene apply names the identity on.
	sceneID string
	name    string
	aliases []string
	urls    []string
	// tagCategory is a tag's provider category (StashDB), or nil.
	tagCategory *ProviderTagCategory
	evidence    json.RawMessage
	confidence  float64
	authority   int64
	observedAt  time.Time
}

// sceneProviderIdentityResult counts what a scene apply did with the
// identities it named: entities created, links added, identities skipped as
// conflicts, and identities held for Match Review.
type sceneProviderIdentityResult struct{ created, linked, conflicts, reviews, removed int }

func sceneProviderIdentityNamespace(provider MetadataProvider, identity sceneProviderIdentity) (string, bool) {
	namespace := strings.TrimSpace(identity.namespace)
	if identity.kind == CatalogEntityTag && provider.claimAdapter() == MetadataProviderAdapterTMDB {
		// Genres and keywords have independent numeric ID spaces. Both
		// aliases can name one canonical tag, but neither may claim the
		// provider's bare movie namespace or a cast/company identity.
		id, err := strconv.ParseInt(identity.externalID, 10, 64)
		return namespace, err == nil && id > 0 && strconv.FormatInt(id, 10) == identity.externalID &&
			(namespace == provider.Key+":genre" || namespace == provider.Key+":keyword")
	}
	if namespace == "" || namespace == provider.Key {
		return provider.Key, true
	}
	if provider.claimAdapter() != MetadataProviderAdapterTMDB {
		return "", false
	}
	expected := provider.Key + ":person"
	if identity.kind == CatalogEntityStudio {
		expected = provider.Key + ":company"
	}
	return namespace, namespace == expected
}

func decodeSceneProviderIdentities(values []ProviderMetadataClaim) ([]sceneProviderIdentity, error) {
	identities := make([]sceneProviderIdentity, 0, 16)
	for _, value := range values {
		switch value.Field {
		case "studio":
			var studio struct {
				ID, Name, Namespace string
				Aliases             []string
				URLs                []struct{ URL string }
			}
			if string(value.ValueJSON) == "null" {
				continue
			}
			if err := json.Unmarshal(value.ValueJSON, &studio); err != nil {
				return nil, ErrMetadataClaimInvalid
			}
			if identity, ok := normalizedSceneProviderIdentity(CatalogEntityStudio, studio.Namespace, studio.ID, studio.Name, value); ok {
				identity.aliases = studio.Aliases
				for _, item := range studio.URLs {
					identity.urls = append(identity.urls, item.URL)
				}
				identities = append(identities, identity)
			}
		case "performers":
			var performers []struct {
				Performer struct{ ID, Name, Namespace string } `json:"performer"`
			}
			if err := json.Unmarshal(value.ValueJSON, &performers); err != nil || len(performers) > 500 {
				return nil, ErrMetadataClaimInvalid
			}
			for _, performer := range performers {
				if identity, ok := normalizedSceneProviderIdentity(CatalogEntityPerformer, performer.Performer.Namespace, performer.Performer.ID,
					performer.Performer.Name, value); ok {
					identities = append(identities, identity)
				}
			}
		case "tags":
			// Aliases and the StashDB category are optional; a
			// provider that sends neither keeps its earlier shape.
			var tags []struct {
				ID, Name, Namespace string
				Aliases             []string
				Category            *ProviderTagCategory
			}
			if err := json.Unmarshal(value.ValueJSON, &tags); err != nil || len(tags) > 500 {
				return nil, ErrMetadataClaimInvalid
			}
			for _, tag := range tags {
				if identity, ok := normalizedSceneProviderIdentity(CatalogEntityTag, tag.Namespace, tag.ID, tag.Name, value); ok {
					identity.aliases = boundedProviderTagAliases(tag.Aliases)
					identity.tagCategory = tag.Category.normalized()
					identities = append(identities, identity)
				}
			}
		}
	}
	return identities, nil
}

// ProviderTagCategory is a stash-box tag category: its name and group
// (ACTION, SCENE or PEOPLE on StashDB). It is stored as a tag's "category"
// claim.
type ProviderTagCategory struct {
	ID    string `json:"id,omitempty"`
	Name  string `json:"name"`
	Group string `json:"group,omitempty"`
}

// normalized trims the category and drops one with neither name nor group.
func (category *ProviderTagCategory) normalized() *ProviderTagCategory {
	if category == nil {
		return nil
	}
	value := ProviderTagCategory{ID: strings.TrimSpace(category.ID), Name: strings.TrimSpace(category.Name),
		Group: strings.ToUpper(strings.TrimSpace(category.Group))}
	if (value.Name == "" && value.Group == "") || len(value.Name) > 120 || len(value.Group) > 40 || len(value.ID) > 191 {
		return nil
	}
	return &value
}

// boundedProviderTagAliases keeps up to 50 non-empty aliases of 240
// characters or fewer, each once.
func boundedProviderTagAliases(values []string) []string {
	result := []string{}
	for _, value := range values {
		value = strings.TrimSpace(value)
		if value == "" || len(value) > 240 || slices.Contains(result, value) {
			continue
		}
		if result = append(result, value); len(result) == 50 {
			break
		}
	}
	return result
}

func normalizedSceneProviderIdentity(kind CatalogEntityKind, namespace, externalID, name string,
	claim ProviderMetadataClaim) (sceneProviderIdentity, bool) {
	namespace, externalID, name = strings.TrimSpace(namespace), strings.TrimSpace(externalID), strings.TrimSpace(name)
	if externalID == "" || len(externalID) > 191 || name == "" || len(name) > 240 {
		return sceneProviderIdentity{}, false
	}
	return sceneProviderIdentity{kind: kind, namespace: namespace, externalID: externalID, name: name,
		evidence: append(json.RawMessage(nil), claim.EvidenceJSON...), confidence: claim.Confidence,
		authority: claim.Authority, observedAt: claim.ObservedAt}, true
}

func (database *Database) createProviderIdentityTx(ctx context.Context, tx *sql.Tx, libraryID, namespace string,
	provider MetadataProvider, identity sceneProviderIdentity, now time.Time) (string, bool, bool, error) {
	entity, err := database.createCatalogEntityTx(ctx, tx, CreateCatalogEntityParams{
		LibraryID: libraryID, Kind: identity.kind, Name: identity.name,
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: namespace, ExternalID: identity.externalID}},
	})
	if err != nil {
		return "", false, false, err
	}
	if err := database.ensureProviderIdentityClaimsTx(ctx, tx, entity.ID, provider, identity, now); err != nil {
		return "", false, false, err
	}
	return entity.ID, true, false, nil
}

func (database *Database) ensureProviderIdentityClaimsTx(ctx context.Context, tx *sql.Tx, entityID string,
	provider MetadataProvider, identity sceneProviderIdentity, now time.Time) error {
	namespace := provider.Key
	if identity.namespace != "" {
		namespace = identity.namespace
	}
	aliasValue, _ := json.Marshal(map[string]string{"namespace": namespace, "externalId": identity.externalID})
	claims := []CreateMetadataClaimParams{
		{Field: "external_alias", Provider: provider.Key, ProviderVersion: provider.Version,
			ValueJSON: aliasValue, EvidenceJSON: identity.evidence, Confidence: identity.confidence,
			Authority: identity.authority, ObservedAt: identity.observedAt},
		{Field: "name", Provider: provider.Key, ProviderVersion: provider.Version,
			ValueJSON: mustMetadataJSON(identity.name), EvidenceJSON: identity.evidence, Confidence: identity.confidence,
			Authority: identity.authority, ObservedAt: identity.observedAt},
	}
	if identity.kind == CatalogEntityTag {
		// A tag's other names and its StashDB category: the Categories page
		// merges duplicate tags by them and keeps genre-type tags.
		if len(identity.aliases) > 0 {
			claims = append(claims, CreateMetadataClaimParams{Field: "aliases", Provider: provider.Key,
				ProviderVersion: provider.Version, ValueJSON: mustMetadataJSON(identity.aliases),
				EvidenceJSON: identity.evidence, Confidence: identity.confidence, Authority: identity.authority,
				ObservedAt: identity.observedAt})
		}
		if identity.tagCategory != nil {
			claims = append(claims, CreateMetadataClaimParams{Field: "category", Provider: provider.Key,
				ProviderVersion: provider.Version, ValueJSON: mustMetadataJSON(identity.tagCategory),
				EvidenceJSON: identity.evidence, Confidence: identity.confidence, Authority: identity.authority,
				ObservedAt: identity.observedAt})
		}
	}
	if identity.kind == CatalogEntityStudio {
		for _, supplemental := range []struct {
			field string
			value any
			set   bool
		}{
			{"aliases", identity.aliases, len(identity.aliases) > 0},
			{"urls", studioURLsJSON(identity.urls), len(identity.urls) > 0},
		} {
			if supplemental.set {
				claims = append(claims, CreateMetadataClaimParams{Field: supplemental.field, Provider: provider.Key,
					ProviderVersion: provider.Version, ValueJSON: mustMetadataJSON(supplemental.value),
					EvidenceJSON: identity.evidence, Confidence: identity.confidence,
					Authority: identity.authority, ObservedAt: identity.observedAt})
			}
		}
	}
	for _, claim := range claims {
		var exists int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM relational_metadata_claims
			WHERE entity_id=? AND field_name=? AND provider=? AND provider_version=? AND value_json=?`), entityID,
			claim.Field, claim.Provider, claim.ProviderVersion, string(claim.ValueJSON)).Scan(&exists); err != nil {
			return fmt.Errorf("check provider identity claim: %w", err)
		}
		if exists == 0 {
			if err := database.insertMetadataClaim(ctx, tx, entityID, claim, now); err != nil {
				return err
			}
		}
	}
	return nil
}

func (database *Database) sceneRelationshipIDsTx(ctx context.Context, tx *sql.Tx, sceneID string,
	kind CatalogEntityKind) ([]string, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT relationship.entity_id
		FROM scene_entity_relationships relationship JOIN catalog_entities entity ON entity.id=relationship.entity_id
		WHERE relationship.scene_id=? AND entity.kind=? ORDER BY relationship.position,relationship.entity_id`), sceneID, kind)
	if err != nil {
		return nil, fmt.Errorf("list scene provider relationships: %w", err)
	}
	defer rows.Close()
	ids := []string{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan scene provider relationship: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scene provider relationships: %w", err)
	}
	return ids, nil
}

func (database *Database) nextSceneRelationshipPositionTx(ctx context.Context, tx *sql.Tx, sceneID string,
	kind CatalogEntityKind) (int, error) {
	var position sql.NullInt64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT MAX(relationship.position)
		FROM scene_entity_relationships relationship JOIN catalog_entities entity ON entity.id=relationship.entity_id
		WHERE relationship.scene_id=? AND entity.kind=?`), sceneID, kind).Scan(&position); err != nil {
		return 0, fmt.Errorf("find next scene provider relationship position: %w", err)
	}
	if position.Valid {
		return int(position.Int64) + 1, nil
	}
	return 0, nil
}

func (database *Database) insertSceneRelationshipTx(ctx context.Context, tx *sql.Tx, sceneID, entityID string,
	position int) error {
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO scene_entity_relationships
		(scene_id,entity_id,position) VALUES (?,?,?)`), sceneID, entityID, position); err != nil {
		return fmt.Errorf("create provider scene relationship: %w", err)
	}
	// A provider's VR tag arrives after the scan; queue the scene for the tag rule.
	return database.sceneTagsChangedTx(ctx, tx, sceneID, entityID)
}

func (database *Database) ensureSceneRelationshipTx(ctx context.Context, tx *sql.Tx, sceneID, entityID string,
	position int) (bool, error) {
	var exists int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM scene_entity_relationships
		WHERE scene_id=? AND entity_id=?`), sceneID, entityID).Scan(&exists); err != nil {
		return false, fmt.Errorf("check provider scene relationship: %w", err)
	}
	if exists > 0 {
		return false, nil
	}
	return true, database.insertSceneRelationshipTx(ctx, tx, sceneID, entityID, position)
}

func mustMetadataJSON(value any) json.RawMessage { encoded, _ := json.Marshal(value); return encoded }

func validProviderClaim(value ProviderMetadataClaim) bool {
	maxValueBytes := 16 << 10
	switch value.Field {
	// Marker sets and provider image lists grow with popularity: a well-known
	// performer's image set passes 16 KiB, and one oversized claim would
	// reject the whole profile it arrived with.
	case "marker_set", "images", "performer_image_set", "studio_image_set", "scene_image_set":
		maxValueBytes = 256 << 10
	case "credits", "tags":
		maxValueBytes = 64 << 10
	}
	return strings.TrimSpace(value.Field) != "" && len(value.Field) <= 80 && len(value.ValueJSON) <= maxValueBytes &&
		len(value.EvidenceJSON) <= 64<<10 && json.Valid(value.ValueJSON) && json.Valid(value.EvidenceJSON) &&
		value.Confidence >= 0 && value.Confidence <= 1 && !value.ObservedAt.IsZero()
}

// ResolveMetadataField resolves one entity field through Claim Resolution.
func (database *Database) ResolveMetadataField(ctx context.Context, entityID, field string) (MetadataResolution, error) {
	return database.resolveEntityClaim(ctx, entityID, field)
}

func (database *Database) ListMetadataClaims(ctx context.Context, entityID, field string) ([]MetadataClaim, error) {
	return database.rankedEntityClaims(ctx, entityID, strings.TrimSpace(field), 200)
}

// scanMetadataClaim scans a claim's stored columns, then any extra columns
// the query selects after them into extra.
func scanMetadataClaim(row rowScanner, extra ...any) (MetadataClaim, error) {
	var claim MetadataClaim
	var value, evidence, observed, created string
	if err := row.Scan(append([]any{&claim.ID, &claim.EntityID, &claim.Field, &value, &claim.Provider,
		&claim.ProviderVersion, &evidence, &claim.Confidence, &claim.Authority, &observed, &created}, extra...)...); err != nil {
		return MetadataClaim{}, fmt.Errorf("scan metadata claim: %w", err)
	}
	claim.ValueJSON, claim.EvidenceJSON = json.RawMessage(value), json.RawMessage(evidence)
	var err error
	if claim.ObservedAt, err = parseTime(observed); err != nil {
		return MetadataClaim{}, fmt.Errorf("parse metadata claim observed time: %w", err)
	}
	if claim.CreatedAt, err = parseTime(created); err != nil {
		return MetadataClaim{}, fmt.Errorf("parse metadata claim created time: %w", err)
	}
	return claim, nil
}

func (database *Database) SetMetadataOverride(ctx context.Context, params SetMetadataOverrideParams) (MetadataOverride, MetadataResolution, error) {
	params.EntityID, params.Field, params.Actor = strings.TrimSpace(params.EntityID), strings.TrimSpace(params.Field), strings.TrimSpace(params.Actor)
	if params.EntityID == "" || params.Field == "" || len(params.Field) > 80 || params.Actor == "" || len(params.Actor) > 191 ||
		len(params.ValueJSON) > 16<<10 || !json.Valid(params.ValueJSON) {
		return MetadataOverride{}, MetadataResolution{}, ErrMetadataClaimInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataOverride{}, MetadataResolution{}, fmt.Errorf("begin metadata override: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if _, err := database.getCatalogEntityTx(ctx, tx, params.EntityID); err != nil {
		return MetadataOverride{}, MetadataResolution{}, err
	}
	var claimCount int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM relational_metadata_claims
		WHERE entity_id = ? AND field_name = ?`), params.EntityID, params.Field).Scan(&claimCount); err != nil {
		return MetadataOverride{}, MetadataResolution{}, fmt.Errorf("count metadata claims before override: %w", err)
	}
	now := time.Now().UTC()
	if claimCount == 0 {
		if err := database.insertMetadataClaim(ctx, tx, params.EntityID, CreateMetadataClaimParams{
			Field: params.Field, ValueJSON: params.ValueJSON, Provider: "manual", ProviderVersion: "manual-v1",
			EvidenceJSON: json.RawMessage(`{"origin":"operator"}`), Confidence: 1, Authority: 100, ObservedAt: now,
		}, now); err != nil {
			return MetadataOverride{}, MetadataResolution{}, err
		}
	}
	candidates, err := database.countEligibleEntityClaims(ctx, tx, params.EntityID, params.Field)
	if err != nil {
		return MetadataOverride{}, MetadataResolution{}, err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET active_key = NULL,
		cleared_at = ?, cleared_by = ? WHERE entity_id = ? AND field_name = ? AND active_key = 'active'`),
		formatTime(now), params.Actor, params.EntityID, params.Field); err != nil {
		return MetadataOverride{}, MetadataResolution{}, fmt.Errorf("replace active metadata override: %w", err)
	}
	id, err := newUUIDv7()
	if err != nil {
		return MetadataOverride{}, MetadataResolution{}, err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO metadata_overrides
		(id, entity_id, field_name, value_json, actor, active_key, created_at, cleared_at, cleared_by)
		VALUES (?, ?, ?, ?, ?, 'active', ?, NULL, '')`), id, params.EntityID, params.Field,
		string(params.ValueJSON), params.Actor, formatTime(now)); err != nil {
		return MetadataOverride{}, MetadataResolution{}, fmt.Errorf("set metadata override: %w", err)
	}
	if err := database.recordOverrideAKAKeysTx(ctx, tx, id, params.Field, string(params.ValueJSON)); err != nil {
		return MetadataOverride{}, MetadataResolution{}, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata", json.RawMessage(`{"operation":"override_set"}`)); err != nil {
		return MetadataOverride{}, MetadataResolution{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetadataOverride{}, MetadataResolution{}, fmt.Errorf("commit metadata override: %w", err)
	}
	override := MetadataOverride{ID: id, EntityID: params.EntityID, Field: params.Field,
		ValueJSON: append(json.RawMessage(nil), params.ValueJSON...), Actor: params.Actor, CreatedAt: now}
	return override, entityOverrideResolution(override, candidates), nil
}

// ClearMetadataOverride clears the field's active override and returns the
// provider claim resolution the field falls back to, or nil when no provider
// claim is eligible. It fails only when there is no active override to clear.
func (database *Database) ClearMetadataOverride(ctx context.Context, entityID, field, actor string) (*MetadataResolution, error) {
	entityID, field, actor = strings.TrimSpace(entityID), strings.TrimSpace(field), strings.TrimSpace(actor)
	if entityID == "" || field == "" || actor == "" || len(field) > 80 || len(actor) > 191 {
		return nil, ErrMetadataOverrideNotFound
	}
	// The value the field falls back to; with no eligible provider claim the
	// override is still cleared and the field reports no resolved value.
	var resolved *MetadataResolution
	resolution, err := database.resolveEntityProviderClaim(ctx, entityID, field)
	switch {
	case err == nil:
		resolved = &resolution
	case !errors.Is(err, ErrMetadataResolutionNotFound):
		return nil, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin metadata override clear: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_overrides SET active_key = NULL,
		cleared_at = ?, cleared_by = ? WHERE entity_id = ? AND field_name = ? AND active_key = 'active'`),
		formatTime(time.Now().UTC()), actor, entityID, field)
	if err != nil {
		return nil, fmt.Errorf("clear metadata override: %w", err)
	}
	affected, _ := result.RowsAffected()
	if affected == 0 {
		return nil, ErrMetadataOverrideNotFound
	}
	if err := database.enqueueCatalogChangedTx(ctx, tx, "catalog.metadata", json.RawMessage(`{"operation":"override_cleared"}`)); err != nil {
		return nil, err
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit metadata override clear: %w", err)
	}
	return resolved, nil
}

func (database *Database) ListMetadataOverrideHistory(ctx context.Context, entityID, field string) ([]MetadataOverride, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, entity_id, field_name, value_json,
		actor, created_at, cleared_at, cleared_by FROM metadata_overrides WHERE entity_id = ? AND field_name = ?
		ORDER BY created_at DESC, id DESC LIMIT 200`), entityID, strings.TrimSpace(field))
	if err != nil {
		return nil, fmt.Errorf("list metadata override history: %w", err)
	}
	defer rows.Close()
	result := []MetadataOverride{}
	for rows.Next() {
		var value, created string
		var cleared sql.NullString
		var override MetadataOverride
		if err := rows.Scan(&override.ID, &override.EntityID, &override.Field, &value, &override.Actor,
			&created, &cleared, &override.ClearedBy); err != nil {
			return nil, fmt.Errorf("scan metadata override: %w", err)
		}
		override.ValueJSON = json.RawMessage(value)
		if override.CreatedAt, err = parseTime(created); err != nil {
			return nil, err
		}
		if cleared.Valid {
			parsed, parseErr := parseTime(cleared.String)
			if parseErr != nil {
				return nil, parseErr
			}
			override.ClearedAt = &parsed
		}
		result = append(result, override)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate metadata override history: %w", err)
	}
	return result, nil
}

func (database *Database) ListMetadataProviderEvents(ctx context.Context, providerID string, limit int, entityIDs ...string) ([]MetadataProviderEvent, error) {
	if strings.TrimSpace(providerID) == "" || limit < 1 || limit > 200 {
		return nil, ErrMetadataProviderInvalid
	}
	query := `SELECT id, provider_id, library_id, action,
		actor, entity_id, detail_json, occurred_at FROM metadata_provider_events WHERE provider_id = ?`
	arguments := []any{providerID}
	if len(entityIDs) > 0 && strings.TrimSpace(entityIDs[0]) != "" {
		query += ` AND entity_id = ?`
		arguments = append(arguments, strings.TrimSpace(entityIDs[0]))
	}
	query += ` ORDER BY occurred_at DESC, id DESC LIMIT ?`
	arguments = append(arguments, limit)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list metadata provider events: %w", err)
	}
	defer rows.Close()
	result := []MetadataProviderEvent{}
	for rows.Next() {
		var event MetadataProviderEvent
		var entity sql.NullString
		var detail, occurred string
		if err := rows.Scan(&event.ID, &event.ProviderID, &event.LibraryID, &event.Action,
			&event.Actor, &entity, &detail, &occurred); err != nil {
			return nil, fmt.Errorf("scan metadata provider event: %w", err)
		}
		event.EntityID = entity.String
		event.DetailJSON = json.RawMessage(detail)
		if event.OccurredAt, err = parseTime(occurred); err != nil {
			return nil, err
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate metadata provider events: %w", err)
	}
	return result, nil
}

func (database *Database) RecordMetadataProviderEvent(ctx context.Context, event MetadataProviderEvent) error {
	event.Action, event.Actor = strings.TrimSpace(event.Action), strings.TrimSpace(event.Actor)
	if event.ProviderID == "" || event.LibraryID == "" || event.Action == "" || len(event.Action) > 40 ||
		event.Actor == "" || len(event.Actor) > 191 {
		return ErrMetadataProviderInvalid
	}
	if event.OccurredAt.IsZero() {
		event.OccurredAt = time.Now().UTC()
	}
	// The standalone event is one atomic insert. Callers recording an event
	// alongside other changes still pass their transaction to the helper.
	return database.insertMetadataProviderEvent(ctx, database.sql, event)
}

func (database *Database) insertMetadataProviderEvent(ctx context.Context, writer sqlWriter, event MetadataProviderEvent) error {
	id := event.ID
	if id == "" {
		var err error
		id, err = newUUIDv7()
		if err != nil {
			return err
		}
	}
	var entity any
	if event.EntityID != "" {
		entity = event.EntityID
	}
	if !json.Valid(event.DetailJSON) {
		event.DetailJSON = json.RawMessage(`{}`)
	}
	statement := `INSERT INTO metadata_provider_events
		(id, provider_id, library_id, action, actor, entity_id, detail_json, occurred_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)`
	if event.ID != "" {
		// Replays must not raise a constraint error and abort a PostgreSQL transaction.
		statement += ` ON CONFLICT (id) DO NOTHING`
	}
	if _, err := writer.ExecContext(ctx, database.bind(statement), id, event.ProviderID, event.LibraryID, event.Action,
		event.Actor, entity, string(event.DetailJSON), formatTime(event.OccurredAt)); err != nil {
		return fmt.Errorf("record metadata provider event: %w", err)
	}
	return nil
}

// normalizedMetadataConnection accepts settings only on a plugin connection:
// up to 8 unique option keys, sorted.
func normalizedMetadataConnection(settings MetadataProviderConnectionSettings, adapter string) (MetadataProviderConnectionSettings, bool) {
	if adapter != MetadataProviderAdapterPlugin && (settings.LocalNetwork() || len(settings.Options) > 0) {
		return MetadataProviderConnectionSettings{}, false
	}
	options := slices.Clone(settings.Options)
	slices.Sort(options)
	if len(options) > 8 || len(slices.Compact(slices.Clone(options))) != len(options) {
		return MetadataProviderConnectionSettings{}, false
	}
	for _, option := range options {
		if !metadataConnectionOptionPattern.MatchString(option) {
			return MetadataProviderConnectionSettings{}, false
		}
	}
	settings.Options = options
	if settings.LocalNetworkConfirmedAt != nil {
		confirmed := settings.LocalNetworkConfirmedAt.UTC()
		settings.LocalNetworkConfirmedAt = &confirmed
	}
	return settings, true
}

// encoded is the stored settings, or NULL when there are none.
func (settings MetadataProviderConnectionSettings) encoded() any {
	if !settings.LocalNetwork() && len(settings.Options) == 0 {
		return nil
	}
	return mustMetadataJSON(settings)
}
