package storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DirectPlayFailureLifetime is how long a device's direct-play failure is
// remembered. A failure only ever changes plans for the device that
// reported it.
const DirectPlayFailureLifetime = 30 * 24 * time.Hour

// EncoderMemoryLifetime is how long a hardware encoder's confirmed bitrate
// overshoot is remembered: a hint about encoder behavior (drivers change),
// not a device capability, so it expires sooner.
const EncoderMemoryLifetime = 7 * 24 * time.Hour

// PlaybackPlanRetention bounds the delivery-share history the admin playback
// summary reads. Plan records name no scene and no account.
const PlaybackPlanRetention = 30 * 24 * time.Hour

var ErrDirectPlayFailureInvalid = errors.New("invalid direct-play failure")

// An account keeps remembered failures for at most this many devices, and a
// device for at most this many source shapes; the least recently failed go
// first.
const (
	DirectPlayDevicesPerAccount = 16
	DirectPlayFailuresPerDevice = 64
)

// directPlayLockNamespace keys the per-account advisory lock ("DPf1").
const directPlayLockNamespace int32 = 0x44506631

// ownerLockKey is a stable 32-bit key for an account digest (hex).
func ownerLockKey(ownerDigest string) int32 {
	value, err := strconv.ParseUint(ownerDigest[:8], 16, 32)
	if err != nil {
		return 0
	}
	return int32(uint32(value))
}

// DirectPlayFailureKey is the source shape a device failed to direct-play:
// the video codec, its profile/level (with bit depth), and a size bucket. A
// failure never names a scene or rendition.
type DirectPlayFailureKey struct {
	VideoCodec   string
	ProfileLevel string
	SizeBucket   string
}

// Delivery classes of a recorded playback plan.
const (
	PlaybackDeliveryDirect         = "direct"
	PlaybackDeliveryRemux          = "remux"
	PlaybackDeliveryAudioOnly      = "audio_only"
	PlaybackDeliveryVideoTranscode = "video_transcode"
)

// PlaybackPlanRecord is one resolved playback plan, kept only to show
// administrators the direct/transcode share and why plans were not direct.
type PlaybackPlanRecord struct {
	DeliveryClass      string
	Immersive          bool
	DirectPlayFallback bool
	ReasonCodes        []string
	CreatedAt          time.Time
}

type PlaybackReasonCount struct {
	Code  string
	Count int64
}

type PlaybackDeliveryCounts struct {
	Total, Direct, Remux, AudioOnly, VideoTranscode int64
}

type PlaybackDeliverySummary struct {
	All, Immersive      PlaybackDeliveryCounts
	DirectPlayFallbacks int64
	TopReasons          []PlaybackReasonCount
}

func validDirectPlayKey(deviceKey string, key DirectPlayFailureKey) bool {
	return len(deviceKey) == 64 && strings.TrimSpace(key.VideoCodec) != "" && len(key.VideoCodec) <= 80 &&
		strings.TrimSpace(key.ProfileLevel) != "" && len(key.ProfileLevel) <= 120 &&
		strings.TrimSpace(key.SizeBucket) != "" && len(key.SizeBucket) <= 24
}

// RecordDirectPlayFailure remembers that the device named by deviceKey (a
// digest of the account and its installation) could not direct-play key,
// for DirectPlayFailureLifetime from now (EncoderMemoryLifetime for the
// encoder memory). ownerDigest is the account's subject digest; it bounds how
// many devices and failures one account keeps.
func (database *Database) RecordDirectPlayFailure(ctx context.Context, ownerDigest, deviceKey string,
	key DirectPlayFailureKey, reason string, now time.Time) error {
	if len(ownerDigest) != 64 || !validDirectPlayKey(deviceKey, key) || strings.TrimSpace(reason) == "" ||
		len(reason) > 40 {
		return ErrDirectPlayFailureInvalid
	}
	nowMS := now.UTC().UnixMilli()
	lifetime := DirectPlayFailureLifetime
	if ownerDigest == EncoderMemoryOwnerDigest {
		lifetime = EncoderMemoryLifetime
	}
	expiresMS := now.Add(lifetime).UTC().UnixMilli()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin direct-play failure: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	// One account's records serialize, so the device and failure bounds hold
	// under concurrent reports.
	if _, err := transaction.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, $2)`,
		directPlayLockNamespace, ownerLockKey(ownerDigest)); err != nil {
		return fmt.Errorf("lock account direct-play failures: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_direct_play_failures
		WHERE expires_at_ms<=?`), nowMS); err != nil {
		return fmt.Errorf("expire direct-play failures: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO playback_direct_play_failures
		(device_key, owner_digest, video_codec, profile_level, size_bucket, reason, failure_count,
		first_failed_at_ms, last_failed_at_ms, expires_at_ms) VALUES (?,?,?,?,?,?,1,?,?,?)
		ON CONFLICT (device_key, video_codec, profile_level, size_bucket) DO UPDATE SET
		reason=excluded.reason, failure_count=playback_direct_play_failures.failure_count+1,
		last_failed_at_ms=excluded.last_failed_at_ms, expires_at_ms=excluded.expires_at_ms`),
		deviceKey, ownerDigest, key.VideoCodec, key.ProfileLevel, key.SizeBucket, reason, nowMS, nowMS,
		expiresMS); err != nil {
		return fmt.Errorf("record direct-play failure: %w", err)
	}
	// Keep the device's most recent failures, then the account's most
	// recently failing devices.
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_direct_play_failures
		WHERE device_key=? AND (video_codec, profile_level, size_bucket) NOT IN (
			SELECT video_codec, profile_level, size_bucket FROM playback_direct_play_failures
			WHERE device_key=? ORDER BY last_failed_at_ms DESC, video_codec, profile_level, size_bucket
			LIMIT ?)`), deviceKey, deviceKey, DirectPlayFailuresPerDevice); err != nil {
		return fmt.Errorf("bound device direct-play failures: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_direct_play_failures
		WHERE owner_digest=? AND device_key NOT IN (
			SELECT device_key FROM playback_direct_play_failures WHERE owner_digest=?
			GROUP BY device_key ORDER BY MAX(last_failed_at_ms) DESC, device_key LIMIT ?)`),
		ownerDigest, ownerDigest, DirectPlayDevicesPerAccount); err != nil {
		return fmt.Errorf("bound account direct-play devices: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit direct-play failure: %w", err)
	}
	return nil
}

// ActiveDirectPlayFailures lists the unexpired failures of one device.
func (database *Database) ActiveDirectPlayFailures(ctx context.Context, deviceKey string,
	now time.Time) ([]DirectPlayFailureKey, error) {
	if len(deviceKey) != 64 {
		return nil, nil
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT video_codec, profile_level, size_bucket
		FROM playback_direct_play_failures WHERE device_key=? AND expires_at_ms>?
		ORDER BY video_codec, profile_level, size_bucket LIMIT 200`), deviceKey, now.UTC().UnixMilli())
	if err != nil {
		return nil, fmt.Errorf("list direct-play failures: %w", err)
	}
	defer func() { _ = rows.Close() }()
	keys := make([]DirectPlayFailureKey, 0)
	for rows.Next() {
		var key DirectPlayFailureKey
		if err := rows.Scan(&key.VideoCodec, &key.ProfileLevel, &key.SizeBucket); err != nil {
			return nil, fmt.Errorf("scan direct-play failure: %w", err)
		}
		keys = append(keys, key)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate direct-play failures: %w", err)
	}
	return keys, nil
}

// CountDirectPlayFailures counts unexpired remembered failures on all devices.
// The encoder memory kept in the same table is not a device's failure, so it
// is not counted.
func (database *Database) CountDirectPlayFailures(ctx context.Context, now time.Time) (int64, error) {
	var count int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM playback_direct_play_failures
		WHERE expires_at_ms>? AND owner_digest<>?`), now.UTC().UnixMilli(), EncoderMemoryOwnerDigest).Scan(&count); err != nil {
		return 0, fmt.Errorf("count direct-play failures: %w", err)
	}
	return count, nil
}

// EncoderMemoryOwnerDigest owns the encoder memory kept in the direct-play
// failure table (a hardware encoder that overshot a conversion's budget). It
// is no account's digest: SHA-256 of "velvet-executor-memory".
const EncoderMemoryOwnerDigest = "9dda1a746cd49896ecbc6bfc7a98bb98d962a63e989599008c6b3dc8da98c7c4"

// DirectPlayFailureScope selects what an administrator's clear forgets.
type DirectPlayFailureScope string

const (
	// DirectPlayFailuresAll is every remembered failure.
	DirectPlayFailuresAll DirectPlayFailureScope = "all"
	// DirectPlayFailuresClients is the failures client devices reported.
	DirectPlayFailuresClients DirectPlayFailureScope = "clients"
	// DirectPlayFailuresEncoders is the hardware encoders' overshoots.
	DirectPlayFailuresEncoders DirectPlayFailureScope = "encoders"
)

// ClearDirectPlayFailures forgets every remembered failure on every device and
// returns how many were removed; next plays try direct again. audit is
// recorded in the same transaction, with the count as its target.
func (database *Database) ClearDirectPlayFailures(ctx context.Context,
	audit RecordAuthorizationAuditEventParams) (int64, error) {
	return database.ClearDirectPlayFailureScope(ctx, DirectPlayFailuresAll, audit)
}

// ClearDirectPlayFailureScope forgets the remembered failures of one scope:
// client devices' (next plays try direct again), hardware encoders' (next
// conversions try the encoder again), or all. audit is recorded in the same
// transaction, with the scope and count as its target.
func (database *Database) ClearDirectPlayFailureScope(ctx context.Context, scope DirectPlayFailureScope,
	audit RecordAuthorizationAuditEventParams) (int64, error) {
	statement, arguments := `DELETE FROM playback_direct_play_failures`, []any{}
	switch scope {
	case DirectPlayFailuresAll:
	case DirectPlayFailuresClients:
		statement, arguments = statement+` WHERE owner_digest<>?`, []any{EncoderMemoryOwnerDigest}
	case DirectPlayFailuresEncoders:
		statement, arguments = statement+` WHERE owner_digest=?`, []any{EncoderMemoryOwnerDigest}
	default:
		return 0, ErrDirectPlayFailureInvalid
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin direct-play failure clear: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	result, err := transaction.ExecContext(ctx, database.bind(statement), arguments...)
	if err != nil {
		return 0, fmt.Errorf("clear direct-play failures: %w", err)
	}
	cleared, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count cleared direct-play failures: %w", err)
	}
	audit.Target = "cleared:" + strconv.FormatInt(cleared, 10)
	if scope != DirectPlayFailuresAll {
		audit.Target = string(scope) + ":" + audit.Target
	}
	if _, err := database.recordAuthorizationAuditEvent(ctx, transaction, audit); err != nil {
		return 0, err
	}
	if err := transaction.Commit(); err != nil {
		return 0, fmt.Errorf("commit direct-play failure clear: %w", err)
	}
	return cleared, nil
}

// PruneDirectPlayFailures deletes up to batch failures that expired by at.
func (database *Database) PruneDirectPlayFailures(ctx context.Context, at time.Time, batch int) (int64, error) {
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM playback_direct_play_failures
		WHERE (device_key, video_codec, profile_level, size_bucket) IN (
			SELECT device_key, video_codec, profile_level, size_bucket FROM playback_direct_play_failures
			WHERE expires_at_ms<=? ORDER BY expires_at_ms LIMIT ?)`), at.UTC().UnixMilli(), max(batch, 1))
	if err != nil {
		return 0, fmt.Errorf("prune direct-play failures: %w", err)
	}
	return result.RowsAffected()
}

// PrunePlaybackPlanRecords deletes up to batch plan records older than
// PlaybackPlanRetention before at.
func (database *Database) PrunePlaybackPlanRecords(ctx context.Context, at time.Time, batch int) (int64, error) {
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM playback_plan_records
		WHERE id IN (SELECT id FROM playback_plan_records WHERE created_at_ms<? ORDER BY created_at_ms LIMIT ?)`),
		at.Add(-PlaybackPlanRetention).UTC().UnixMilli(), max(batch, 1))
	if err != nil {
		return 0, fmt.Errorf("prune playback plan records: %w", err)
	}
	return result.RowsAffected()
}

func validDeliveryClass(value string) bool {
	switch value {
	case PlaybackDeliveryDirect, PlaybackDeliveryRemux, PlaybackDeliveryAudioOnly, PlaybackDeliveryVideoTranscode:
		return true
	}
	return false
}

// RecordPlaybackPlan keeps one plan's delivery class and reasons, and drops
// records older than PlaybackPlanRetention.
func (database *Database) RecordPlaybackPlan(ctx context.Context, record PlaybackPlanRecord) error {
	if !validDeliveryClass(record.DeliveryClass) || len(record.ReasonCodes) > 20 {
		return fmt.Errorf("record playback plan: invalid record")
	}
	for _, code := range record.ReasonCodes {
		if strings.TrimSpace(code) == "" || len(code) > 80 {
			return fmt.Errorf("record playback plan: invalid reason")
		}
	}
	if record.CreatedAt.IsZero() {
		record.CreatedAt = time.Now()
	}
	reasons := record.ReasonCodes
	if reasons == nil {
		reasons = []string{}
	}
	reasonsJSON, err := json.Marshal(reasons)
	if err != nil {
		return fmt.Errorf("encode playback plan reasons: %w", err)
	}
	id, err := newUUIDv7()
	if err != nil {
		return fmt.Errorf("create playback plan record identifier: %w", err)
	}
	createdMS := record.CreatedAt.UTC().UnixMilli()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback plan record: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_plan_records WHERE created_at_ms<?`),
		record.CreatedAt.Add(-PlaybackPlanRetention).UTC().UnixMilli()); err != nil {
		return fmt.Errorf("expire playback plan records: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO playback_plan_records
		(id, created_at_ms, delivery_class, immersive, direct_play_fallback, reason_codes_json) VALUES (?,?,?,?,?,?)`),
		id, createdMS, record.DeliveryClass, record.Immersive, record.DirectPlayFallback, string(reasonsJSON)); err != nil {
		return fmt.Errorf("record playback plan: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit playback plan record: %w", err)
	}
	return nil
}

// SummarizePlaybackPlans counts plans recorded at or after since, by delivery
// class (all and immersive), and the most frequent reasons a plan was not
// direct.
func (database *Database) SummarizePlaybackPlans(ctx context.Context, since time.Time, topReasons int) (PlaybackDeliverySummary, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT delivery_class, immersive, direct_play_fallback,
		reason_codes_json FROM playback_plan_records WHERE created_at_ms>=? ORDER BY created_at_ms DESC LIMIT 200000`),
		since.UTC().UnixMilli())
	if err != nil {
		return PlaybackDeliverySummary{}, fmt.Errorf("summarize playback plans: %w", err)
	}
	defer func() { _ = rows.Close() }()
	var summary PlaybackDeliverySummary
	reasonCounts := map[string]int64{}
	for rows.Next() {
		var class, reasonsJSON string
		var immersive, fallback bool
		if err := rows.Scan(&class, &immersive, &fallback, &reasonsJSON); err != nil {
			return PlaybackDeliverySummary{}, fmt.Errorf("scan playback plan record: %w", err)
		}
		summary.All.add(class)
		if immersive {
			summary.Immersive.add(class)
		}
		if fallback {
			summary.DirectPlayFallbacks++
		}
		if class == PlaybackDeliveryDirect {
			continue
		}
		var reasons []string
		if json.Unmarshal([]byte(reasonsJSON), &reasons) != nil {
			continue
		}
		for _, reason := range reasons {
			reasonCounts[reason]++
		}
	}
	if err := rows.Err(); err != nil {
		return PlaybackDeliverySummary{}, fmt.Errorf("iterate playback plan records: %w", err)
	}
	summary.TopReasons = make([]PlaybackReasonCount, 0, len(reasonCounts))
	for code, count := range reasonCounts {
		summary.TopReasons = append(summary.TopReasons, PlaybackReasonCount{Code: code, Count: count})
	}
	sort.Slice(summary.TopReasons, func(left, right int) bool {
		if summary.TopReasons[left].Count != summary.TopReasons[right].Count {
			return summary.TopReasons[left].Count > summary.TopReasons[right].Count
		}
		return summary.TopReasons[left].Code < summary.TopReasons[right].Code
	})
	if topReasons > 0 && len(summary.TopReasons) > topReasons {
		summary.TopReasons = summary.TopReasons[:topReasons]
	}
	return summary, nil
}

func (counts *PlaybackDeliveryCounts) add(class string) {
	counts.Total++
	switch class {
	case PlaybackDeliveryDirect:
		counts.Direct++
	case PlaybackDeliveryRemux:
		counts.Remux++
	case PlaybackDeliveryAudioOnly:
		counts.AudioOnly++
	case PlaybackDeliveryVideoTranscode:
		counts.VideoTranscode++
	}
}

// inspectedAudioStreams are a completed inspection's audio streams; nil
// when unknown or unreadable. A negative bitrate reads as unknown.
func inspectedAudioStreams(audioStreamsJSON string) []AudioStream {
	var streams []AudioStream
	if strings.TrimSpace(audioStreamsJSON) == "" || json.Unmarshal([]byte(audioStreamsJSON), &streams) != nil {
		return nil
	}
	for index := range streams {
		streams[index].Bitrate = max(streams[index].Bitrate, 0)
	}
	return streams
}
