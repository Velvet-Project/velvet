package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
)

// Roles of an approved provider host. Only the endpoint host may receive the
// provider credential.
const (
	MetadataProviderHostEndpoint = "endpoint"
	MetadataProviderHostImage    = "image"
)

// MetadataProviderHostApproval is an administrator's grant of one provider
// host to a plugin that declares providerEndpointHosts. It is stored with the
// provider row and names the host it grants, so a changed endpoint host is
// not approved until an administrator approves it again.
type MetadataProviderHostApproval struct {
	Host       string    `json:"host"`
	Role       string    `json:"role"`
	ApprovedAt time.Time `json:"approvedAt"`
	ApprovedBy string    `json:"approvedBy"`
}

// ProviderHostCandidates are the hosts an administrator may approve for the
// provider: its endpoint host and its image hosts, in that order.
func (provider MetadataProvider) ProviderHostCandidates() []MetadataProviderHostApproval {
	return metadataHostCandidates(provider.Endpoint, provider.ImageHosts)
}

// ApprovedProviderHosts returns the approved endpoint host ("" when the
// current endpoint host is not approved) and the approved image hosts that
// the provider still records, sorted.
func (provider MetadataProvider) ApprovedProviderHosts() (string, []string) {
	endpoint, images := "", []string{}
	for _, candidate := range provider.ProviderHostCandidates() {
		for _, approval := range provider.HostApprovals {
			if approval.Host != candidate.Host || approval.Role != candidate.Role {
				continue
			}
			if candidate.Role == MetadataProviderHostEndpoint {
				endpoint = candidate.Host
			} else {
				images = append(images, candidate.Host)
			}
		}
	}
	sort.Strings(images)
	return endpoint, images
}

func metadataHostCandidates(endpoint string, imageHosts []string) []MetadataProviderHostApproval {
	candidates := []MetadataProviderHostApproval{}
	if host := metadataProviderEndpointHost(endpoint); host != "" {
		candidates = append(candidates, MetadataProviderHostApproval{Host: host, Role: MetadataProviderHostEndpoint})
	}
	for _, host := range imageHosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if host != "" {
			candidates = append(candidates, MetadataProviderHostApproval{Host: host, Role: MetadataProviderHostImage})
		}
	}
	return candidates
}

// metadataHostApprovals turns requested hosts into unstamped approvals. Every
// host must be the endpoint host or an image host; a host that is both is
// approved in both roles.
func metadataHostApprovals(hosts []string, endpoint string, imageHosts []string) ([]MetadataProviderHostApproval, bool) {
	candidates := metadataHostCandidates(endpoint, imageHosts)
	approvals := []MetadataProviderHostApproval{}
	seen := map[string]struct{}{}
	for _, host := range hosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if _, duplicate := seen[host]; duplicate || host == "" {
			return nil, false
		}
		seen[host] = struct{}{}
		matched := false
		for _, candidate := range candidates {
			if candidate.Host == host {
				approvals = append(approvals, candidate)
				matched = true
			}
		}
		if !matched {
			return nil, false
		}
	}
	return approvals, true
}

func stampMetadataHostApprovals(approvals []MetadataProviderHostApproval, actor string, now time.Time) {
	for index := range approvals {
		approvals[index].ApprovedAt, approvals[index].ApprovedBy = now, actor
	}
}

// SetMetadataProviderHostApprovals replaces a provider's host approvals with
// hosts, each of which must be its endpoint host or one of its image hosts.
// A host that stays approved keeps its original grant; omitted hosts are
// revoked. The change is recorded as a provider event.
func (database *Database) SetMetadataProviderHostApprovals(ctx context.Context, id string, hosts []string,
	actor string) (MetadataProvider, error) {
	actor = strings.TrimSpace(actor)
	if strings.TrimSpace(id) == "" || actor == "" || len(actor) > 191 || len(hosts) > 64 {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return MetadataProvider{}, fmt.Errorf("begin metadata provider host approval: %w", err)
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
	approvals, valid := metadataHostApprovals(hosts, provider.Endpoint, provider.ImageHosts)
	if !valid {
		return MetadataProvider{}, ErrMetadataProviderInvalid
	}
	now := time.Now().UTC()
	for index, approval := range approvals {
		approvals[index].ApprovedAt, approvals[index].ApprovedBy = now, actor
		for _, existing := range provider.HostApprovals {
			if existing.Host == approval.Host && existing.Role == approval.Role {
				approvals[index] = existing
			}
		}
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET approved_hosts_json=?, updated_at=?
		WHERE id=?`), mustMetadataJSON(approvals), formatTime(now), id); err != nil {
		return MetadataProvider{}, fmt.Errorf("update metadata provider host approvals: %w", err)
	}
	approved := make([]string, 0, len(approvals))
	for _, approval := range approvals {
		approved = append(approved, approval.Role+":"+approval.Host)
	}
	if err := database.insertMetadataProviderEvent(ctx, tx, MetadataProviderEvent{ProviderID: id,
		LibraryID: provider.LibraryID, Action: MetadataProviderHostsApproved, Actor: actor,
		DetailJSON: mustMetadataJSON(map[string]any{"approvedHosts": approved}), OccurredAt: now}); err != nil {
		return MetadataProvider{}, err
	}
	if err := tx.Commit(); err != nil {
		return MetadataProvider{}, fmt.Errorf("commit metadata provider host approval: %w", err)
	}
	provider.HostApprovals, provider.UpdatedAt = approvals, now
	return provider, nil
}

// metadataPresetHosts are the hosts of the first-party provider presets,
// approved when a preset connection is created. The backfill below approves
// them for connections created before approvals existed.
var metadataPresetHosts = map[string]struct {
	endpoint string
	images   []string
}{
	"stashdb":   {"stashdb.org", []string{"stashdb.org", "images.stashdb.org"}},
	"fansdb":    {"fansdb.cc", []string{"fansdb.cc", "images.fansdb.cc", "cdn.fansdb.cc"}},
	"theporndb": {"theporndb.net", []string{"theporndb.net", "cdn.theporndb.net"}},
	"tmdb":      {"api.themoviedb.org", []string{"image.tmdb.org"}},
}

// approvePresetProviderHosts approves, for every existing preset connection
// still on its preset endpoint host, that host and the preset image hosts it
// records. Custom endpoints stay unapproved until an administrator approves
// them.
func approvePresetProviderHosts(ctx context.Context, database *Database, transaction *sql.Tx) error {
	rows, err := transaction.QueryContext(ctx, `SELECT id, provider_key, endpoint, image_hosts_json FROM metadata_providers`)
	if err != nil {
		return fmt.Errorf("list metadata providers for host approval: %w", err)
	}
	type pending struct{ id, approvals string }
	updates := []pending{}
	for rows.Next() {
		var id, key, endpoint, imageHostsJSON string
		if err := rows.Scan(&id, &key, &endpoint, &imageHostsJSON); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan metadata provider for host approval: %w", err)
		}
		preset, known := metadataPresetHosts[key]
		if !known || metadataProviderEndpointHost(endpoint) != preset.endpoint {
			continue
		}
		var imageHosts []string
		_ = json.Unmarshal([]byte(imageHostsJSON), &imageHosts)
		hosts := []string{preset.endpoint}
		for _, host := range imageHosts {
			host = strings.ToLower(strings.TrimSpace(host))
			if host != preset.endpoint && containsMetadataHost(preset.images, host) {
				hosts = append(hosts, host)
			}
		}
		approvals, valid := metadataHostApprovals(hosts, endpoint, imageHosts)
		if !valid {
			continue
		}
		stampMetadataHostApprovals(approvals, "system:preset", time.Now().UTC())
		updates = append(updates, pending{id: id, approvals: string(mustMetadataJSON(approvals))})
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close metadata providers for host approval: %w", err)
	}
	if err := rows.Err(); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return fmt.Errorf("iterate metadata providers for host approval: %w", err)
	}
	for _, update := range updates {
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET approved_hosts_json=? WHERE id=?`),
			update.approvals, update.id); err != nil {
			return fmt.Errorf("approve preset metadata provider hosts: %w", err)
		}
	}
	return nil
}

func containsMetadataHost(hosts []string, host string) bool {
	for _, candidate := range hosts {
		if candidate == host {
			return true
		}
	}
	return false
}

// builtInMetadataAdapterPlugins are the first-party plugins that replaced the
// built-in tmdb and stash_box adapters, under the IDs they had when this
// migration was written; MigrateLegacyPluginIDs moves them after migrations.
var builtInMetadataAdapterPlugins = map[string]string{
	MetadataProviderAdapterTMDB:     "app.velvet.metadata.tmdb",
	MetadataProviderAdapterStashBox: "app.velvet.metadata.stashbox",
}

// moveBuiltInMetadataProvidersToPlugins points every tmdb and stash_box
// provider at its plugin. It approves the provider's endpoint host, which the
// built-in adapter already reached, and the preset image hosts it records,
// keeping every existing approval as granted. Custom image hosts stay pending
// for an administrator. Nothing else about the provider changes, so it is
// safe to run again: moved rows no longer match.
func moveBuiltInMetadataProvidersToPlugins(ctx context.Context, database *Database, transaction *sql.Tx) error {
	rows, err := transaction.QueryContext(ctx, `SELECT id, adapter_kind, endpoint, image_hosts_json, approved_hosts_json
		FROM metadata_providers WHERE adapter_kind IN ('tmdb','stash_box') ORDER BY id`)
	if err != nil {
		return fmt.Errorf("list built-in metadata providers: %w", err)
	}
	type pending struct{ id, pluginID, approvals string }
	updates := []pending{}
	now := time.Now().UTC()
	for rows.Next() {
		var id, adapter, endpoint, imageHostsJSON, approvalsJSON string
		if err := rows.Scan(&id, &adapter, &endpoint, &imageHostsJSON, &approvalsJSON); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan built-in metadata provider: %w", err)
		}
		var imageHosts []string
		_ = json.Unmarshal([]byte(imageHostsJSON), &imageHosts)
		approvals := []MetadataProviderHostApproval{}
		if json.Unmarshal([]byte(approvalsJSON), &approvals) != nil {
			approvals = []MetadataProviderHostApproval{}
		}
		endpointHost := metadataProviderEndpointHost(endpoint)
		var presetImages []string
		for _, preset := range metadataPresetHosts {
			if preset.endpoint == endpointHost {
				presetImages = preset.images
			}
		}
		for _, candidate := range metadataHostCandidates(endpoint, imageHosts) {
			if candidate.Role == MetadataProviderHostImage && !containsMetadataHost(presetImages, candidate.Host) {
				continue
			}
			approved := false
			for _, existing := range approvals {
				approved = approved || (existing.Host == candidate.Host && existing.Role == candidate.Role)
			}
			if !approved {
				candidate.ApprovedAt, candidate.ApprovedBy = now, "system:migration"
				approvals = append(approvals, candidate)
			}
		}
		updates = append(updates, pending{id: id, pluginID: builtInMetadataAdapterPlugins[adapter],
			approvals: string(mustMetadataJSON(approvals))})
	}
	if err := rows.Close(); err != nil {
		return fmt.Errorf("close built-in metadata providers: %w", err)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate built-in metadata providers: %w", err)
	}
	for _, update := range updates {
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET adapter_kind=?, plugin_id=?,
			approved_hosts_json=? WHERE id=?`), MetadataProviderAdapterPlugin, update.pluginID, update.approvals,
			update.id); err != nil {
			return fmt.Errorf("move built-in metadata provider to its plugin: %w", err)
		}
	}
	return nil
}
