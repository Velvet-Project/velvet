package storage_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPostgresPlaybackNetworkCapsLastTwoHoursAfterTheLastDownshift(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPostgresTestDatabase(t)
	device, other, owner := strings.Repeat("c", 64), strings.Repeat("d", 64), strings.Repeat("0", 64)
	now := time.Now().UTC().Truncate(time.Millisecond)
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, now); err != nil || found {
		t.Fatalf("empty device: found=%t err=%v", found, err)
	}
	if err := database.RecordPlaybackNetworkDownshift(ctx, owner, device, 8_000_000, now); err != nil {
		t.Fatal(err)
	}
	record, found, err := database.ActivePlaybackNetworkCap(ctx, device, now.Add(119*time.Minute))
	if err != nil || !found || record.DeviceKey != device || record.Bitrate != 8_000_000 || record.OwnerDigest != owner ||
		!record.DownshiftedAt.Equal(now) || !record.UpdatedAt.Equal(now) {
		t.Fatalf("within 2h: %#v found=%t err=%v", record, found, err)
	}
	if err := database.UpdatePlaybackNetworkCap(ctx, device, 16_000_000, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	record, found, err = database.ActivePlaybackNetworkCap(ctx, device, now.Add(119*time.Minute))
	if err != nil || !found || record.Bitrate != 16_000_000 || !record.UpdatedAt.Equal(now.Add(30*time.Minute)) ||
		!record.DownshiftedAt.Equal(now) {
		t.Fatalf("after a step up: %#v found=%t err=%v", record, found, err)
	}
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, now.Add(2*time.Hour)); err != nil || found {
		t.Fatalf("at expiry: found=%t err=%v", found, err)
	}
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, now.Add(121*time.Minute)); err != nil || found {
		t.Fatalf("after expiry: found=%t err=%v", found, err)
	}
	if err := database.UpdatePlaybackNetworkCap(ctx, other, 4_000_000, now); err != nil {
		t.Fatal(err)
	}
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, other, now); err != nil || found {
		t.Fatalf("step up on a device without a cap: found=%t err=%v", found, err)
	}
	later := now.Add(100 * time.Minute)
	if err := database.RecordPlaybackNetworkDownshift(ctx, owner, device, 4_000_000, later); err != nil {
		t.Fatal(err)
	}
	if record, found, err = database.ActivePlaybackNetworkCap(ctx, device, later.Add(119*time.Minute)); err != nil || !found ||
		record.Bitrate != 4_000_000 {
		t.Fatalf("after a second downshift: %#v found=%t err=%v", record, found, err)
	}
	if err := database.ClearPlaybackNetworkCap(ctx, device); err != nil {
		t.Fatal(err)
	}
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, later); err != nil || found {
		t.Fatalf("after clearing the cap: found=%t err=%v", found, err)
	}
	if err := database.RecordPlaybackNetworkDownshift(ctx, owner, other, 6_000_000, now); err != nil {
		t.Fatal(err)
	}
	if pruned, err := database.PrunePlaybackNetworkCaps(ctx, now.Add(3*time.Hour), 10); err != nil || pruned != 1 {
		t.Fatalf("pruned %d, err %v", pruned, err)
	}
	for _, invalid := range []func() error{
		func() error { return database.RecordPlaybackNetworkDownshift(ctx, "short", device, 1, now) },
		func() error { return database.RecordPlaybackNetworkDownshift(ctx, owner, "short", 1, now) },
		func() error { return database.RecordPlaybackNetworkDownshift(ctx, owner, device, 0, now) },
	} {
		if err := invalid(); !errors.Is(err, storage.ErrPlaybackNetworkCapInvalid) {
			t.Fatalf("invalid record accepted: %v", err)
		}
	}
}

func TestPostgresPlaybackNetworkCapsEvictTheLeastRecentlyUpdatedDevice(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPostgresTestDatabase(t)
	owner, otherOwner := strings.Repeat("a", 64), strings.Repeat("b", 64)
	otherDevice := strings.Repeat("c", 64)
	now := time.Now().UTC().Truncate(time.Millisecond)
	var devices [17]string
	for index := range devices {
		devices[index] = fmt.Sprintf("%064x", index+1)
	}

	if err := database.RecordPlaybackNetworkDownshift(ctx, otherOwner, otherDevice, 8_000_000, now); err != nil {
		t.Fatal(err)
	}
	for index, device := range devices[:16] {
		if err := database.RecordPlaybackNetworkDownshift(ctx, owner, device, 8_000_000, now.Add(time.Duration(index)*time.Minute)); err != nil {
			t.Fatalf("record device %d: %v", index+1, err)
		}
	}
	if err := database.UpdatePlaybackNetworkCap(ctx, devices[0], 16_000_000, now.Add(16*time.Minute)); err != nil {
		t.Fatal(err)
	}
	after := now.Add(17 * time.Minute)
	if err := database.RecordPlaybackNetworkDownshift(ctx, owner, devices[16], 8_000_000, after); err != nil {
		t.Fatal(err)
	}
	for index, device := range devices {
		want := index != 1
		if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, after); err != nil || found != want {
			t.Fatalf("device %d: found=%t want=%t err=%v", index+1, found, want, err)
		}
	}
	if _, found, err := database.ActivePlaybackNetworkCap(ctx, otherDevice, after); err != nil || !found {
		t.Fatalf("other account's device: found=%t err=%v", found, err)
	}
}

func TestPostgresPlaybackNetworkCapsExpireBeforeEvictingLiveDevices(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := openPostgresTestDatabase(t)
	owner := strings.Repeat("a", 64)
	now := time.Now().UTC().Truncate(time.Millisecond)
	var devices [17]string
	for index := range devices {
		devices[index] = fmt.Sprintf("%064x", index+1)
	}
	for index, device := range devices[:16] {
		if err := database.RecordPlaybackNetworkDownshift(ctx, owner, device, 8_000_000, now.Add(time.Duration(index)*time.Minute)); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.UpdatePlaybackNetworkCap(ctx, devices[0], 16_000_000, now.Add(30*time.Minute)); err != nil {
		t.Fatal(err)
	}
	atExpiry := now.Add(storage.PlaybackNetworkCapLifetime)
	if err := database.RecordPlaybackNetworkDownshift(ctx, owner, devices[16], 8_000_000, atExpiry); err != nil {
		t.Fatal(err)
	}
	for index, device := range devices[1:] {
		if _, found, err := database.ActivePlaybackNetworkCap(ctx, device, atExpiry); err != nil || !found {
			t.Fatalf("live device %d evicted: found=%t err=%v", index+2, found, err)
		}
	}
	if pruned, err := database.PrunePlaybackNetworkCaps(ctx, atExpiry, 16); err != nil || pruned != 0 {
		t.Fatalf("expired rows left for pruning: %d, err=%v", pruned, err)
	}
}
