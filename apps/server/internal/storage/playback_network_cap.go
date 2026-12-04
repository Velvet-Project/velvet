package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// PlaybackNetworkCapLifetime is how long a device's network cap is kept after its last downshift.
const PlaybackNetworkCapLifetime = 2 * time.Hour

const (
	playbackNetworkCapsPerAccount         = 16
	playbackNetworkCapLockNamespace int32 = 0x504e6331 // PNc1
)

var ErrPlaybackNetworkCapInvalid = errors.New("invalid playback network cap")

// PlaybackNetworkCap is one account device's network bitrate cap in bits/s.
type PlaybackNetworkCap struct {
	DeviceKey, OwnerDigest   string
	Bitrate                  int64
	DownshiftedAt, UpdatedAt time.Time
}

func validNetworkCap(deviceKey string, bitrate int64) bool {
	return len(deviceKey) == 64 && bitrate > 0 && bitrate <= 1_000_000_000_000
}

func networkCapCutoff(now time.Time) int64 {
	return now.Add(-PlaybackNetworkCapLifetime).UTC().UnixMilli()
}

// RecordPlaybackNetworkDownshift stores the device's cap after a downshift and restarts its life.
func (database *Database) RecordPlaybackNetworkDownshift(ctx context.Context, ownerDigest, deviceKey string,
	bitrate int64, now time.Time) error {
	if len(ownerDigest) != 64 || !validNetworkCap(deviceKey, bitrate) {
		return ErrPlaybackNetworkCapInvalid
	}
	nowMS := now.UTC().UnixMilli()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin playback network downshift: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if _, err := transaction.ExecContext(ctx, `SELECT pg_advisory_xact_lock($1, $2)`,
		playbackNetworkCapLockNamespace, ownerLockKey(ownerDigest)); err != nil {
		return fmt.Errorf("lock account playback network caps: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO playback_network_caps
		(device_key, owner_digest, bitrate, downshifted_at_ms, updated_at_ms) VALUES (?,?,?,?,?)
		ON CONFLICT (device_key) DO UPDATE SET owner_digest=excluded.owner_digest, bitrate=excluded.bitrate,
		downshifted_at_ms=excluded.downshifted_at_ms, updated_at_ms=excluded.updated_at_ms`),
		deviceKey, ownerDigest, bitrate, nowMS, nowMS); err != nil {
		return fmt.Errorf("record playback network downshift: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_network_caps
		WHERE owner_digest=? AND downshifted_at_ms<=?`), ownerDigest, networkCapCutoff(now)); err != nil {
		return fmt.Errorf("expire account playback network caps: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM playback_network_caps
		WHERE owner_digest=? AND device_key NOT IN (
			SELECT device_key FROM playback_network_caps WHERE owner_digest=?
			ORDER BY updated_at_ms DESC, device_key LIMIT ?)`), ownerDigest, ownerDigest, playbackNetworkCapsPerAccount); err != nil {
		return fmt.Errorf("bound account playback network caps: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit playback network downshift: %w", err)
	}
	return nil
}

// UpdatePlaybackNetworkCap changes a live cap after a step up without extending its life.
func (database *Database) UpdatePlaybackNetworkCap(ctx context.Context, deviceKey string, bitrate int64,
	now time.Time) error {
	if !validNetworkCap(deviceKey, bitrate) {
		return ErrPlaybackNetworkCapInvalid
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE playback_network_caps SET bitrate=?, updated_at_ms=?
		WHERE device_key=? AND downshifted_at_ms>?`), bitrate, now.UTC().UnixMilli(), deviceKey, networkCapCutoff(now)); err != nil {
		return fmt.Errorf("update playback network cap: %w", err)
	}
	return nil
}

// ClearPlaybackNetworkCap forgets the device's cap once a step up removed it.
func (database *Database) ClearPlaybackNetworkCap(ctx context.Context, deviceKey string) error {
	if len(deviceKey) != 64 {
		return ErrPlaybackNetworkCapInvalid
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM playback_network_caps WHERE device_key=?`),
		deviceKey); err != nil {
		return fmt.Errorf("clear playback network cap: %w", err)
	}
	return nil
}

// ActivePlaybackNetworkCap reads the device's cap within PlaybackNetworkCapLifetime of its last downshift.
func (database *Database) ActivePlaybackNetworkCap(ctx context.Context, deviceKey string,
	now time.Time) (PlaybackNetworkCap, bool, error) {
	if len(deviceKey) != 64 {
		return PlaybackNetworkCap{}, false, nil
	}
	var record PlaybackNetworkCap
	var downshiftedMS, updatedMS int64
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT device_key, owner_digest, bitrate,
		downshifted_at_ms, updated_at_ms FROM playback_network_caps WHERE device_key=? AND downshifted_at_ms>?`),
		deviceKey, networkCapCutoff(now)).Scan(&record.DeviceKey, &record.OwnerDigest, &record.Bitrate, &downshiftedMS, &updatedMS)
	if errors.Is(err, sql.ErrNoRows) {
		return PlaybackNetworkCap{}, false, nil
	}
	if err != nil {
		return PlaybackNetworkCap{}, false, fmt.Errorf("read playback network cap: %w", err)
	}
	record.DownshiftedAt, record.UpdatedAt = time.UnixMilli(downshiftedMS).UTC(), time.UnixMilli(updatedMS).UTC()
	return record, true, nil
}

// PrunePlaybackNetworkCaps deletes up to batch caps that expired by at.
func (database *Database) PrunePlaybackNetworkCaps(ctx context.Context, at time.Time, batch int) (int64, error) {
	cutoff := networkCapCutoff(at)
	// Recheck expiration on the target row in case a concurrent downshift refreshed it.
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM playback_network_caps
		WHERE downshifted_at_ms<=? AND device_key IN (
			SELECT device_key FROM playback_network_caps WHERE downshifted_at_ms<=? ORDER BY downshifted_at_ms LIMIT ?)`),
		cutoff, cutoff, max(batch, 1))
	if err != nil {
		return 0, fmt.Errorf("prune playback network caps: %w", err)
	}
	return result.RowsAffected()
}
