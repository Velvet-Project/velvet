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
	"sort"
	"strings"
	"time"
)

var (
	ErrInvalidClientPolicy  = errors.New("client policy is invalid")
	ErrClientPolicyConflict = errors.New("client policy revision conflict")
	ErrClientPolicyDenied   = errors.New("client policy denies the operation")
)

const ClientPolicyCacheTTL = 5 * time.Minute

// TranscodeLimitAuto is the stored value of an Auto transcode limit, resolved at plan time.
const TranscodeLimitAuto int64 = -1

// The transcode limit values the admin menus offer.
var (
	transcodeHeightValues  = []int64{TranscodeLimitAuto, 0, 1080, 1440, 2160}
	vrTranscodeWidthValues = []int64{TranscodeLimitAuto, 0, 2880, 4096, 5760, 8192}
)

type ClientPolicyRules struct {
	ImagesAllowed             bool     `json:"imagesAllowed"`
	GalleriesAllowed          bool     `json:"galleriesAllowed"`
	OriginalMediaAllowed      bool     `json:"originalMediaAllowed"`
	DownloadsAllowed          bool     `json:"downloadsAllowed"`
	OfflineStorageAllowed     bool     `json:"offlineStorageAllowed"`
	CastingAllowed            bool     `json:"castingAllowed"`
	ExternalPlaybackAllowed   bool     `json:"externalPlaybackAllowed"`
	ImmersivePlaybackAllowed  bool     `json:"immersivePlaybackAllowed"`
	PassthroughAllowed        bool     `json:"passthroughAllowed"`
	MixedRealityAllowed       bool     `json:"mixedRealityAllowed"`
	SpatialSensingAllowed     bool     `json:"spatialSensingAllowed"`
	InteractiveDevicesAllowed bool     `json:"interactiveDevicesAllowed"`
	MaxDownloadItems          int64    `json:"maxDownloadItems"`
	MaxDownloadBytes          int64    `json:"maxDownloadBytes"`
	DownloadRetentionHours    int64    `json:"downloadRetentionHours"`
	MaxPlaybackWidth          int64    `json:"maxPlaybackWidth"`
	MaxPlaybackHeight         int64    `json:"maxPlaybackHeight"`
	MaxPlaybackBitrate        int64    `json:"maxPlaybackBitrate"`
	MaxTranscodeHeight        int64    `json:"maxTranscodeHeight"`  // Flat conversion output limit, with -1 for Auto and 0 for no limit.
	MaxVRTranscodeWidth       int64    `json:"maxVRTranscodeWidth"` // VR conversion output limit, with -1 for Auto and 0 for no limit.
	AutoTranscodeHeight       bool     `json:"-"`                   // Auto also applies beside the explicit flat limit.
	AutoVRTranscodeWidth      bool     `json:"-"`                   // Auto also applies beside the explicit VR limit.
	AllowedRenditionClasses   []string `json:"allowedRenditionClasses"`
}

type ClientPolicyPatch struct {
	ImagesAllowed             *bool     `json:"imagesAllowed,omitempty"`
	GalleriesAllowed          *bool     `json:"galleriesAllowed,omitempty"`
	OriginalMediaAllowed      *bool     `json:"originalMediaAllowed,omitempty"`
	DownloadsAllowed          *bool     `json:"downloadsAllowed,omitempty"`
	OfflineStorageAllowed     *bool     `json:"offlineStorageAllowed,omitempty"`
	CastingAllowed            *bool     `json:"castingAllowed,omitempty"`
	ExternalPlaybackAllowed   *bool     `json:"externalPlaybackAllowed,omitempty"`
	ImmersivePlaybackAllowed  *bool     `json:"immersivePlaybackAllowed,omitempty"`
	PassthroughAllowed        *bool     `json:"passthroughAllowed,omitempty"`
	MixedRealityAllowed       *bool     `json:"mixedRealityAllowed,omitempty"`
	SpatialSensingAllowed     *bool     `json:"spatialSensingAllowed,omitempty"`
	InteractiveDevicesAllowed *bool     `json:"interactiveDevicesAllowed,omitempty"`
	MaxDownloadItems          *int64    `json:"maxDownloadItems,omitempty"`
	MaxDownloadBytes          *int64    `json:"maxDownloadBytes,omitempty"`
	DownloadRetentionHours    *int64    `json:"downloadRetentionHours,omitempty"`
	MaxPlaybackWidth          *int64    `json:"maxPlaybackWidth,omitempty"`
	MaxPlaybackHeight         *int64    `json:"maxPlaybackHeight,omitempty"`
	MaxPlaybackBitrate        *int64    `json:"maxPlaybackBitrate,omitempty"`
	MaxTranscodeHeight        *int64    `json:"maxTranscodeHeight,omitempty"`
	MaxVRTranscodeWidth       *int64    `json:"maxVRTranscodeWidth,omitempty"`
	AllowedRenditionClasses   *[]string `json:"allowedRenditionClasses,omitempty"`
}

type ClientPolicyScope struct {
	Environment string            `json:"environment"`
	Kind        string            `json:"kind"`
	ID          string            `json:"id"`
	Patch       ClientPolicyPatch `json:"policy"`
	Revision    int64             `json:"revision"`
	CreatedAt   time.Time         `json:"createdAt"`
	UpdatedAt   time.Time         `json:"updatedAt"`
}

type ClientPolicyContext struct {
	Environment   string
	LibraryID     string
	Roles         []string
	SubjectDigest string
	DeviceClass   string
}

type EffectiveClientPolicy struct {
	Version         string            `json:"version"`
	Environment     string            `json:"environment"`
	Revision        int64             `json:"revision"`
	ExpiresAt       time.Time         `json:"expiresAt"`
	CacheTTLSeconds int64             `json:"cacheTtlSeconds"`
	AppliedScopes   []string          `json:"appliedScopes"`
	Rules           ClientPolicyRules `json:"rules"`
	// AccountID is the requesting account's principal identity digest, the
	// same value as the offline authorization context's subject. Set only on
	// a policy resolved for the caller itself.
	AccountID string `json:"accountId,omitempty"`
}

func DefaultClientPolicy(environment string, now time.Time) EffectiveClientPolicy {
	return EffectiveClientPolicy{Version: "v1", Environment: normalizePolicyEnvironment(environment),
		ExpiresAt: now.UTC().Add(ClientPolicyCacheTTL), CacheTTLSeconds: int64(ClientPolicyCacheTTL / time.Second),
		AppliedScopes: []string{"built_in:default"}, Rules: ClientPolicyRules{
			ImagesAllowed: true, GalleriesAllowed: true, OriginalMediaAllowed: true,
			DownloadsAllowed: true, OfflineStorageAllowed: true, CastingAllowed: true,
			ExternalPlaybackAllowed: true, ImmersivePlaybackAllowed: true, PassthroughAllowed: true,
			MixedRealityAllowed: true, SpatialSensingAllowed: true, InteractiveDevicesAllowed: true,
			MaxDownloadItems: 100, MaxDownloadBytes: 100 << 30,
			DownloadRetentionHours: 720, MaxPlaybackWidth: 32768, MaxPlaybackHeight: 32768,
			MaxPlaybackBitrate:      1_000_000_000_000,
			MaxTranscodeHeight:      TranscodeLimitAuto,
			MaxVRTranscodeWidth:     TranscodeLimitAuto,
			AllowedRenditionClasses: []string{"stream", "original", "offline"},
		}}
}

func SubjectDigest(subject string) string {
	sum := sha256.Sum256([]byte(subject))
	return hex.EncodeToString(sum[:])
}

// clientPolicyRevisionStep keeps revisions, the clock in nanoseconds, exact in
// JavaScript: its numbers are 256 apart there, so only whole microseconds come
// back from a browser unchanged.
const clientPolicyRevisionStep = int64(time.Microsecond)

// publicClientPolicyRevision is the revision clients see and send back. Rows
// written by earlier releases hold single nanoseconds.
func publicClientPolicyRevision(stored int64) int64 {
	return stored - stored%clientPolicyRevisionStep
}

func (database *Database) UpsertClientPolicyScope(ctx context.Context, environment, kind, id string,
	patch ClientPolicyPatch, expectedRevision int64) (ClientPolicyScope, error) {
	environment, kind, id = normalizePolicyEnvironment(environment), strings.TrimSpace(kind), strings.TrimSpace(id)
	if !validClientPolicyScope(kind, id) || validateClientPolicyPatch(patch) != nil || expectedRevision < 0 {
		return ClientPolicyScope{}, ErrInvalidClientPolicy
	}
	payload, err := json.Marshal(patch)
	if err != nil {
		return ClientPolicyScope{}, ErrInvalidClientPolicy
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return ClientPolicyScope{}, fmt.Errorf("begin client policy update: %w", err)
	}
	defer tx.Rollback()
	var current int64
	var createdAtText string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT revision,created_at FROM client_policy_scopes
		WHERE environment=? AND scope_kind=? AND scope_id=?`), environment, kind, id).Scan(&current, &createdAtText)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return ClientPolicyScope{}, fmt.Errorf("read client policy revision: %w", err)
	}
	if (errors.Is(err, sql.ErrNoRows) && expectedRevision != 0) || (!errors.Is(err, sql.ErrNoRows) && publicClientPolicyRevision(current) != expectedRevision) {
		return ClientPolicyScope{}, ErrClientPolicyConflict
	}
	now := time.Now().UTC()
	createdAt := now
	if createdAtText != "" {
		createdAt, err = parseTime(createdAtText)
		if err != nil {
			return ClientPolicyScope{}, fmt.Errorf("parse client policy creation: %w", err)
		}
	}
	revision := publicClientPolicyRevision(now.UnixNano())
	if revision <= current {
		revision = publicClientPolicyRevision(current) + clientPolicyRevisionStep
	}
	var written sql.Result
	if errors.Is(err, sql.ErrNoRows) {
		written, err = tx.ExecContext(ctx, database.bind(`INSERT INTO client_policy_scopes
			(environment,scope_kind,scope_id,policy_json,revision,created_at,updated_at) VALUES (?,?,?,?,?,?,?)
			ON CONFLICT DO NOTHING`),
			environment, kind, id, string(payload), revision, formatTime(now), formatTime(now))
	} else {
		written, err = tx.ExecContext(ctx, database.bind(`UPDATE client_policy_scopes SET policy_json=?,revision=?,updated_at=?
			WHERE environment=? AND scope_kind=? AND scope_id=? AND revision=?`), string(payload), revision,
			formatTime(now), environment, kind, id, current)
	}
	if err != nil {
		return ClientPolicyScope{}, fmt.Errorf("write client policy scope: %w", err)
	}
	// Another save committed between the read above and this write.
	if affected, err := written.RowsAffected(); err != nil {
		return ClientPolicyScope{}, fmt.Errorf("write client policy scope: %w", err)
	} else if affected == 0 {
		return ClientPolicyScope{}, ErrClientPolicyConflict
	}
	if err := tx.Commit(); err != nil {
		return ClientPolicyScope{}, fmt.Errorf("commit client policy scope: %w", err)
	}
	return ClientPolicyScope{Environment: environment, Kind: kind, ID: id, Patch: patch,
		Revision: revision, CreatedAt: createdAt, UpdatedAt: now}, nil
}

func (database *Database) ListClientPolicyScopes(ctx context.Context, environment string) ([]ClientPolicyScope, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT environment,scope_kind,scope_id,policy_json,
		revision,created_at,updated_at FROM client_policy_scopes WHERE environment=?
		ORDER BY scope_kind,scope_id`), normalizePolicyEnvironment(environment))
	if err != nil {
		return nil, fmt.Errorf("list client policy scopes: %w", err)
	}
	defer rows.Close()
	items := make([]ClientPolicyScope, 0)
	for rows.Next() {
		var item ClientPolicyScope
		var payload, createdAt, updatedAt string
		if err := rows.Scan(&item.Environment, &item.Kind, &item.ID, &payload, &item.Revision, &createdAt, &updatedAt); err != nil {
			return nil, fmt.Errorf("scan client policy scope: %w", err)
		}
		if err := json.Unmarshal([]byte(payload), &item.Patch); err != nil {
			return nil, fmt.Errorf("decode client policy scope: %w", err)
		}
		item.Revision = publicClientPolicyRevision(item.Revision)
		item.CreatedAt, err = parseTime(createdAt)
		if err != nil {
			return nil, err
		}
		item.UpdatedAt, err = parseTime(updatedAt)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

func (database *Database) ResolveClientPolicy(ctx context.Context, input ClientPolicyContext) (EffectiveClientPolicy, error) {
	policy := DefaultClientPolicy(input.Environment, time.Now())
	scopes, err := database.ListClientPolicyScopes(ctx, input.Environment)
	if err != nil {
		return EffectiveClientPolicy{}, err
	}
	roleSet := map[string]bool{}
	for _, role := range input.Roles {
		roleSet[strings.TrimSpace(role)] = true
	}
	type matched struct {
		order int
		scope ClientPolicyScope
	}
	matches := make([]matched, 0)
	for _, scope := range scopes {
		order := -1
		switch scope.Kind {
		case "installation":
			if scope.ID == "default" {
				order = 0
			}
		case "library":
			if scope.ID == input.LibraryID {
				order = 1
			}
		case "role":
			if roleSet[scope.ID] {
				order = 2
			}
		case "subject":
			if scope.ID == input.SubjectDigest {
				order = 3
			}
		case "device_class":
			if scope.ID == input.DeviceClass {
				order = 4
			}
		}
		if order >= 0 {
			matches = append(matches, matched{order, scope})
		}
	}
	sort.Slice(matches, func(i, j int) bool {
		if matches[i].order != matches[j].order {
			return matches[i].order < matches[j].order
		}
		return matches[i].scope.ID < matches[j].scope.ID
	})
	for _, match := range matches {
		if match.scope.Kind == "installation" {
			seedTranscodeLimits(&policy.Rules, match.scope.Patch)
		}
		applyClientPolicyPatch(&policy.Rules, match.scope.Patch)
		policy.AppliedScopes = append(policy.AppliedScopes, match.scope.Kind+":"+match.scope.ID)
		if match.scope.Revision > policy.Revision {
			policy.Revision = match.scope.Revision
		}
	}
	return policy, nil
}

func (database *Database) AuthorizeClientDownload(ctx context.Context, environment, subjectDigest,
	libraryID, renditionID string, sizeBytes int64, policy EffectiveClientPolicy) error {
	if !policy.Rules.DownloadsAllowed || !policy.Rules.OriginalMediaAllowed ||
		!containsPolicyClass(policy.Rules.AllowedRenditionClasses, "original") || sizeBytes < 0 {
		return ErrClientPolicyDenied
	}
	return database.reserveClientDownload(ctx, environment, subjectDigest, libraryID, renditionID, sizeBytes, policy)
}

// AuthorizeConvertedClientDownload reserves download quota for a converted
// copy: it needs downloads, offline storage and the offline class, not
// original media.
func (database *Database) AuthorizeConvertedClientDownload(ctx context.Context, environment, subjectDigest,
	libraryID, reservationID string, sizeBytes int64, policy EffectiveClientPolicy) error {
	if !policy.Rules.DownloadsAllowed || !policy.Rules.OfflineStorageAllowed ||
		!containsPolicyClass(policy.Rules.AllowedRenditionClasses, "offline") || sizeBytes < 0 {
		return ErrClientPolicyDenied
	}
	return database.reserveClientDownload(ctx, environment, subjectDigest, libraryID, reservationID, sizeBytes, policy)
}

func (database *Database) reserveClientDownload(ctx context.Context, environment, subjectDigest,
	libraryID, renditionID string, sizeBytes int64, policy EffectiveClientPolicy) error {
	now := time.Now().UTC()
	expiresAt := now.Add(time.Duration(policy.Rules.DownloadRetentionHours) * time.Hour)
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin download authorization: %w", err)
	}
	defer tx.Rollback()
	// Serialize quota reservations per account. A renewal replaces its prior byte reservation and extends
	// retention, so old accounting cannot expire before a newly issued grant.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, environment+":"+subjectDigest); err != nil {
		return fmt.Errorf("lock download quota: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM client_policy_download_items WHERE environment=? AND subject_digest=? AND expires_at<=?`), environment, subjectDigest, formatTime(now)); err != nil {
		return fmt.Errorf("expire download authorization: %w", err)
	}
	var existing int64
	var previousBytes int64
	var previousExpiry string
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*),COALESCE(SUM(size_bytes),0),COALESCE(MAX(expires_at),'') FROM client_policy_download_items WHERE environment=? AND subject_digest=? AND library_id=? AND rendition_id=?`), environment, subjectDigest, libraryID, renditionID).Scan(&existing, &previousBytes, &previousExpiry); err != nil {
		return fmt.Errorf("read download authorization: %w", err)
	}
	if previousExpiry != "" {
		previous, err := parseTime(previousExpiry)
		if err != nil {
			return fmt.Errorf("read prior download expiry: %w", err)
		}
		if previous.After(expiresAt) {
			expiresAt = previous
		}
	}
	sizeBytes = max(sizeBytes, previousBytes)
	var count, bytes int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*),COALESCE(SUM(size_bytes),0) FROM client_policy_download_items WHERE environment=? AND subject_digest=?`), environment, subjectDigest).Scan(&count, &bytes); err != nil {
		return fmt.Errorf("read download usage: %w", err)
	}
	if count+1-existing > policy.Rules.MaxDownloadItems || sizeBytes > policy.Rules.MaxDownloadBytes || bytes-previousBytes > policy.Rules.MaxDownloadBytes-sizeBytes {
		return ErrClientPolicyDenied
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO client_policy_download_items
        (environment,subject_digest,library_id,rendition_id,size_bytes,expires_at,created_at) VALUES (?,?,?,?,?,?,?)
        ON CONFLICT(environment,subject_digest,library_id,rendition_id) DO UPDATE SET size_bytes=excluded.size_bytes,expires_at=excluded.expires_at`),
		environment, subjectDigest, libraryID, renditionID, sizeBytes, formatTime(expiresAt), formatTime(now)); err != nil {
		return fmt.Errorf("record download authorization: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit download authorization: %w", err)
	}
	return nil
}

func applyClientPolicyPatch(rules *ClientPolicyRules, patch ClientPolicyPatch) {
	and := func(current *bool, next *bool) {
		if next != nil {
			*current = *current && *next
		}
	}
	and(&rules.ImagesAllowed, patch.ImagesAllowed)
	and(&rules.GalleriesAllowed, patch.GalleriesAllowed)
	and(&rules.OriginalMediaAllowed, patch.OriginalMediaAllowed)
	and(&rules.DownloadsAllowed, patch.DownloadsAllowed)
	and(&rules.OfflineStorageAllowed, patch.OfflineStorageAllowed)
	and(&rules.CastingAllowed, patch.CastingAllowed)
	and(&rules.ExternalPlaybackAllowed, patch.ExternalPlaybackAllowed)
	and(&rules.ImmersivePlaybackAllowed, patch.ImmersivePlaybackAllowed)
	and(&rules.PassthroughAllowed, patch.PassthroughAllowed)
	and(&rules.MixedRealityAllowed, patch.MixedRealityAllowed)
	and(&rules.SpatialSensingAllowed, patch.SpatialSensingAllowed)
	and(&rules.InteractiveDevicesAllowed, patch.InteractiveDevicesAllowed)
	min := func(current *int64, next *int64) {
		if next != nil && *next < *current {
			*current = *next
		}
	}
	min(&rules.MaxDownloadItems, patch.MaxDownloadItems)
	min(&rules.MaxDownloadBytes, patch.MaxDownloadBytes)
	min(&rules.DownloadRetentionHours, patch.DownloadRetentionHours)
	min(&rules.MaxPlaybackWidth, patch.MaxPlaybackWidth)
	min(&rules.MaxPlaybackHeight, patch.MaxPlaybackHeight)
	min(&rules.MaxPlaybackBitrate, patch.MaxPlaybackBitrate)
	mergeTranscodeLimit(&rules.MaxTranscodeHeight, &rules.AutoTranscodeHeight, patch.MaxTranscodeHeight)
	mergeTranscodeLimit(&rules.MaxVRTranscodeWidth, &rules.AutoVRTranscodeWidth, patch.MaxVRTranscodeWidth)
	if patch.AllowedRenditionClasses != nil {
		allowed := map[string]bool{}
		for _, value := range *patch.AllowedRenditionClasses {
			allowed[value] = true
		}
		filtered := rules.AllowedRenditionClasses[:0]
		for _, value := range rules.AllowedRenditionClasses {
			if allowed[value] {
				filtered = append(filtered, value)
			}
		}
		rules.AllowedRenditionClasses = filtered
	}
}

// seedTranscodeLimits starts from the installation's own transcode limits because Auto is its default.
func seedTranscodeLimits(rules *ClientPolicyRules, patch ClientPolicyPatch) {
	if patch.MaxTranscodeHeight != nil {
		rules.MaxTranscodeHeight, rules.AutoTranscodeHeight = *patch.MaxTranscodeHeight, false
	}
	if patch.MaxVRTranscodeWidth != nil {
		rules.MaxVRTranscodeWidth, rules.AutoVRTranscodeWidth = *patch.MaxVRTranscodeWidth, false
	}
}

// mergeTranscodeLimit keeps the lowest explicit limit, ignores no limit, and preserves Auto alongside an explicit limit.
func mergeTranscodeLimit(current *int64, auto *bool, next *int64) {
	if next == nil || *next == 0 {
		return
	}
	switch value := *next; {
	case value == TranscodeLimitAuto:
		if *current > 0 {
			*auto = true
		} else {
			*current = TranscodeLimitAuto
		}
	case *current == TranscodeLimitAuto:
		*current, *auto = value, true
	case *current == 0 || value < *current:
		*current = value
	}
}

func validateClientPolicyPatch(patch ClientPolicyPatch) error {
	if patch.ImagesAllowed == nil && patch.GalleriesAllowed == nil && patch.OriginalMediaAllowed == nil &&
		patch.DownloadsAllowed == nil && patch.OfflineStorageAllowed == nil && patch.CastingAllowed == nil &&
		patch.ExternalPlaybackAllowed == nil && patch.ImmersivePlaybackAllowed == nil &&
		patch.PassthroughAllowed == nil && patch.MixedRealityAllowed == nil && patch.SpatialSensingAllowed == nil &&
		patch.InteractiveDevicesAllowed == nil && patch.MaxDownloadItems == nil && patch.MaxDownloadBytes == nil &&
		patch.DownloadRetentionHours == nil && patch.MaxPlaybackWidth == nil && patch.MaxPlaybackHeight == nil &&
		patch.MaxPlaybackBitrate == nil && patch.MaxTranscodeHeight == nil && patch.MaxVRTranscodeWidth == nil &&
		patch.AllowedRenditionClasses == nil {
		return ErrInvalidClientPolicy
	}
	for _, value := range []*int64{patch.MaxDownloadItems, patch.MaxDownloadBytes, patch.DownloadRetentionHours,
		patch.MaxPlaybackWidth, patch.MaxPlaybackHeight, patch.MaxPlaybackBitrate} {
		if value != nil && *value < 1 {
			return ErrInvalidClientPolicy
		}
	}
	if patch.MaxDownloadItems != nil && *patch.MaxDownloadItems > 100000 {
		return ErrInvalidClientPolicy
	}
	if patch.MaxDownloadBytes != nil && *patch.MaxDownloadBytes > 1<<50 {
		return ErrInvalidClientPolicy
	}
	if patch.DownloadRetentionHours != nil && *patch.DownloadRetentionHours > 8760 {
		return ErrInvalidClientPolicy
	}
	if patch.AllowedRenditionClasses != nil {
		if len(*patch.AllowedRenditionClasses) < 1 || len(*patch.AllowedRenditionClasses) > 3 {
			return ErrInvalidClientPolicy
		}
		seen := map[string]bool{}
		for _, value := range *patch.AllowedRenditionClasses {
			if value != "stream" && value != "original" && value != "offline" || seen[value] {
				return ErrInvalidClientPolicy
			}
			seen[value] = true
		}
	}
	if (patch.MaxTranscodeHeight != nil && !slices.Contains(transcodeHeightValues, *patch.MaxTranscodeHeight)) ||
		(patch.MaxVRTranscodeWidth != nil && !slices.Contains(vrTranscodeWidthValues, *patch.MaxVRTranscodeWidth)) {
		return ErrInvalidClientPolicy
	}
	return nil
}

func validClientPolicyScope(kind, id string) bool {
	if id == "" || len(id) > 191 || strings.ContainsAny(id, "\x00\r\n") {
		return false
	}
	switch kind {
	case "installation":
		return id == "default"
	case "library":
		return isUUID(id)
	case "role":
		return len(id) <= 64
	case "subject":
		_, err := hex.DecodeString(id)
		return len(id) == 64 && err == nil
	case "device_class":
		return id == "web" || id == "ios" || id == "android" || id == "macos" || id == "tv" || id == "xr" || id == "protocol" || id == "unknown"
	}
	return false
}

func normalizePolicyEnvironment(value string) string {
	if strings.TrimSpace(value) == "demo" {
		return "demo"
	}
	return "production"
}
func containsPolicyClass(values []string, expected string) bool {
	for _, value := range values {
		if value == expected {
			return true
		}
	}
	return false
}
