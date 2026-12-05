package storage_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

func TestPostgresDirectPlayFailuresAreRememberedPerDeviceForThirtyDays(t *testing.T) {
	t.Parallel()
	assertDirectPlayFailureMemory(t, openPostgresTestDatabase(t))
}

func TestDirectPlayFailuresAreRememberedPerDeviceForThirtyDays(t *testing.T) {
	t.Parallel()
	assertDirectPlayFailureMemory(t, openReconciliationDatabase(t))
}

func TestPostgresPlaybackPlanRecordsSummarizeDeliveryShareAndReasons(t *testing.T) {
	t.Parallel()
	assertPlaybackPlanSummary(t, openPostgresTestDatabase(t))
}

func TestPlaybackPlanRecordsSummarizeDeliveryShareAndReasons(t *testing.T) {
	t.Parallel()
	assertPlaybackPlanSummary(t, openReconciliationDatabase(t))
}

func TestPostgresCanonicalRenditionsCarryInspectedProfileAndLevel(t *testing.T) {
	t.Parallel()
	assertRenditionProfileAndLevel(t, openPostgresTestDatabase(t))
}

func assertDirectPlayFailureMemory(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	deviceA, deviceB, owner := strings.Repeat("a", 64), strings.Repeat("b", 64), strings.Repeat("0", 64)
	key := storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main 10|183|10", SizeBucket: "8k"}
	now := time.Now()
	if err := database.RecordDirectPlayFailure(ctx, owner, deviceA, key, "decode_error", now); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordDirectPlayFailure(ctx, owner, deviceA, key, "no_first_frame", now.Add(time.Minute)); err != nil {
		t.Fatalf("repeat failure: %v", err)
	}
	if err := database.RecordDirectPlayFailure(ctx, owner, "short", key, "decode_error", now); err == nil {
		t.Fatal("a device key that is not a digest was accepted")
	}
	active, err := database.ActiveDirectPlayFailures(ctx, deviceA, now.Add(29*24*time.Hour))
	if err != nil || len(active) != 1 || active[0] != key {
		t.Fatalf("device A within 30 days = %#v %v", active, err)
	}
	other, err := database.ActiveDirectPlayFailures(ctx, deviceB, now)
	if err != nil || len(other) != 0 {
		t.Fatalf("device B saw device A's failure: %#v %v", other, err)
	}
	expired, err := database.ActiveDirectPlayFailures(ctx, deviceA, now.Add(31*24*time.Hour))
	if err != nil || len(expired) != 0 {
		t.Fatalf("failure outlived 30 days: %#v %v", expired, err)
	}
	if count, err := database.CountDirectPlayFailures(ctx, now); err != nil || count != 1 {
		t.Fatalf("count = %d %v", count, err)
	}
	if err := database.RecordDirectPlayFailure(ctx, owner, deviceB, key, "stalled", now); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordDirectPlayFailure(ctx, owner, deviceA, storage.DirectPlayFailureKey{VideoCodec: "hevc",
		ProfileLevel: "", SizeBucket: "8k"}, "decode_error", now); err == nil {
		t.Fatal("a failure without profile/level was remembered")
	}
	cleared, err := database.ClearDirectPlayFailures(ctx, storage.RecordAuthorizationAuditEventParams{
		ActorKind: "oidc_user", ActorSubjectDigest: strings.Repeat("d", 64), ActorRole: "admin",
		Action: "playback.direct_play_failures.clear", Outcome: "succeeded", RequestID: "request-1"})
	if err != nil || cleared != 2 {
		t.Fatalf("cleared = %d %v", cleared, err)
	}
	events, err := database.ListAuthorizationAuditEvents(ctx, 10)
	if err != nil || len(events) != 1 || events[0].Target != "cleared:2" {
		t.Fatalf("clear audit = %#v %v", events, err)
	}
	if _, err := database.ClearDirectPlayFailures(ctx, storage.RecordAuthorizationAuditEventParams{}); err == nil {
		t.Fatal("a clear without a valid audit event committed")
	}
	if active, err := database.ActiveDirectPlayFailures(ctx, deviceA, now); err != nil || len(active) != 0 {
		t.Fatalf("cleared failure still active: %#v %v", active, err)
	}
}

func assertPlaybackPlanSummary(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	now := time.Now()
	for _, record := range []storage.PlaybackPlanRecord{
		{DeliveryClass: storage.PlaybackDeliveryDirect, Immersive: true, CreatedAt: now.Add(-time.Hour)},
		{DeliveryClass: storage.PlaybackDeliveryVideoTranscode, Immersive: true,
			ReasonCodes: []string{"resolution_exceeds_client"}, CreatedAt: now.Add(-2 * time.Hour)},
		{DeliveryClass: storage.PlaybackDeliveryVideoTranscode, Immersive: true, DirectPlayFallback: true,
			ReasonCodes: []string{"client_requested", "direct_play_failed_reported"}, CreatedAt: now.Add(-3 * time.Hour)},
		{DeliveryClass: storage.PlaybackDeliveryRemux, ReasonCodes: []string{"container_unsupported"},
			CreatedAt: now.Add(-48 * time.Hour)},
		{DeliveryClass: storage.PlaybackDeliveryAudioOnly, ReasonCodes: []string{"audio_conversion_required",
			"resolution_exceeds_client"}, CreatedAt: now.Add(-72 * time.Hour)},
		{DeliveryClass: storage.PlaybackDeliveryVideoTranscode, ReasonCodes: []string{"video_codec_unsupported"},
			CreatedAt: now.Add(-9 * 24 * time.Hour)},
	} {
		if err := database.RecordPlaybackPlan(ctx, record); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.RecordPlaybackPlan(ctx, storage.PlaybackPlanRecord{DeliveryClass: "teleport"}); err == nil {
		t.Fatal("an unknown delivery class was recorded")
	}
	day, err := database.SummarizePlaybackPlans(ctx, now.Add(-24*time.Hour), 10)
	if err != nil {
		t.Fatal(err)
	}
	if day.All != (storage.PlaybackDeliveryCounts{Total: 3, Direct: 1, VideoTranscode: 2}) ||
		day.Immersive != day.All || day.DirectPlayFallbacks != 1 || len(day.TopReasons) != 3 {
		t.Fatalf("24h summary = %#v", day)
	}
	week, err := database.SummarizePlaybackPlans(ctx, now.Add(-7*24*time.Hour), 2)
	if err != nil {
		t.Fatal(err)
	}
	if week.All != (storage.PlaybackDeliveryCounts{Total: 5, Direct: 1, Remux: 1, AudioOnly: 1, VideoTranscode: 2}) ||
		week.Immersive.Total != 3 || len(week.TopReasons) != 2 ||
		week.TopReasons[0] != (storage.PlaybackReasonCount{Code: "resolution_exceeds_client", Count: 2}) {
		t.Fatalf("7d summary = %#v", week)
	}
	// Records past the 30-day retention are dropped on the next record.
	if err := database.RecordPlaybackPlan(ctx, storage.PlaybackPlanRecord{DeliveryClass: storage.PlaybackDeliveryDirect,
		CreatedAt: now.Add(40 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	all, err := database.SummarizePlaybackPlans(ctx, now.Add(-365*24*time.Hour), 10)
	if err != nil || all.All.Total != 1 {
		t.Fatalf("retention kept %#v %v", all.All, err)
	}
}

func assertRenditionProfileAndLevel(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	library := createReconciliationLibrary(t, database, "Profiles")
	source := createReconciliationSource(t, database, library.ID, "Media", t.TempDir())
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{LibraryID: library.ID, SourceID: source.ID,
		RelativePath: "vr.mp4", SHA256: strings.Repeat("c", 64), Size: 100, ModifiedAt: now, ObservedAt: now}}); err != nil {
		t.Fatal(err)
	}
	work, err := database.ClaimPendingInspection(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.CompleteInspection(ctx, storage.InspectionResult{BlobID: work.BlobID, Container: "mov,mp4",
		VideoCodec: "hevc", VideoProfile: "Main 10", VideoLevel: "183", Width: 8192, Height: 4096, DurationMS: 60_000,
		FrameRate: "60/1", HDRFormat: "dolby_vision", DolbyVisionProfile: 8, DolbyVisionLevel: 9,
		DolbyVisionCompatibility: 1, ChromaSubsampling: "420",
		Colour: storage.VideoColour{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc", Range: "tv"},
		Audio: []storage.AudioStream{{Codec: "eac3", Channels: 6, Bitrate: 1_536_000, Default: true},
			{Codec: "aac", Channels: 2, Language: "fra", Title: "Commentaire"}}}); err != nil {
		t.Fatal(err)
	}
	scenes, err := database.ListScenes(ctx, library.ID)
	if err != nil || len(scenes) == 0 {
		t.Fatalf("scenes = %#v %v", scenes, err)
	}
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	rendition := graph.Editions[0].Presentations[0].Renditions[0].Rendition
	if rendition.VideoProfile != "Main 10" || rendition.VideoLevel != "183" || rendition.FrameRate != "60/1" ||
		rendition.DolbyVisionProfile != 8 || rendition.DolbyVisionLevel != 9 || rendition.DolbyVisionCompatibility != 1 ||
		rendition.ChromaSubsampling != "420" || rendition.AudioBitrate != 1_536_000 ||
		rendition.Colour != (storage.VideoColour{Primaries: "bt2020", Transfer: "smpte2084", Matrix: "bt2020nc", Range: "tv"}) {
		t.Fatalf("rendition = %#v", rendition)
	}
	if len(rendition.AudioStreams) != 2 || !rendition.AudioStreams[0].Default ||
		rendition.AudioStreams[1] != (storage.AudioStream{Codec: "aac", Channels: 2, Language: "fra", Title: "Commentaire"}) {
		t.Fatalf("audio streams = %#v", rendition.AudioStreams)
	}
}

func TestPostgresDirectPlayFailuresAreBoundedAndPruned(t *testing.T) {
	t.Parallel()
	assertDirectPlayFailureBounds(t, openPostgresTestDatabase(t))
}

func TestDirectPlayFailuresAreBoundedAndPruned(t *testing.T) {
	t.Parallel()
	assertDirectPlayFailureBounds(t, openReconciliationDatabase(t))
}

func assertDirectPlayFailureBounds(t *testing.T, database *storage.Database) {
	t.Helper()
	ctx := context.Background()
	owner, other := strings.Repeat("1", 64), strings.Repeat("2", 64)
	now := time.Now()
	device := func(index int) string { return fmt.Sprintf("%064x", index) }
	for index := range storage.DirectPlayFailuresPerDevice + 5 {
		key := storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: fmt.Sprintf("main|%d|10", index), SizeBucket: "8k"}
		if err := database.RecordDirectPlayFailure(ctx, owner, device(0), key, "decode_error",
			now.Add(time.Duration(index)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if keys, err := database.ActiveDirectPlayFailures(ctx, device(0), now); err != nil ||
		len(keys) != storage.DirectPlayFailuresPerDevice {
		t.Fatalf("device kept %d failures %v", len(keys), err)
	}
	key := storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main 10|183|10", SizeBucket: "8k"}
	for index := 1; index <= storage.DirectPlayDevicesPerAccount+2; index++ {
		if err := database.RecordDirectPlayFailure(ctx, owner, device(index), key, "stalled",
			now.Add(time.Hour+time.Duration(index)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.RecordDirectPlayFailure(ctx, other, device(999), key, "stalled", now); err != nil {
		t.Fatal(err)
	}
	if keys, _ := database.ActiveDirectPlayFailures(ctx, device(0), now); len(keys) != 0 {
		t.Fatalf("the account's least recent device was kept: %d", len(keys))
	}
	if keys, _ := database.ActiveDirectPlayFailures(ctx, device(storage.DirectPlayDevicesPerAccount+2), now); len(keys) != 1 {
		t.Fatalf("the account's newest device was dropped")
	}
	if keys, _ := database.ActiveDirectPlayFailures(ctx, device(999), now); len(keys) != 1 {
		t.Fatalf("another account's device was dropped by this account's cap")
	}
	pruned, err := database.PruneDirectPlayFailures(ctx, now.Add(31*24*time.Hour), 5)
	if err != nil || pruned != 5 {
		t.Fatalf("pruned %d %v", pruned, err)
	}
	if err := database.RecordPlaybackPlan(ctx, storage.PlaybackPlanRecord{DeliveryClass: storage.PlaybackDeliveryDirect,
		CreatedAt: now.Add(-40 * 24 * time.Hour)}); err != nil {
		t.Fatal(err)
	}
	if pruned, err := database.PrunePlaybackPlanRecords(ctx, now, 100); err != nil || pruned != 1 {
		t.Fatalf("pruned plan records %d %v", pruned, err)
	}
}

func TestDirectPlaySchemaFromAnEarlierBuildConverges(t *testing.T) {
	t.Parallel()
	dsn := storagetest.DSN(t)
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	if err := storage.RevertToDirectPlayRoundZeroForTest(ctx, database); err != nil {
		t.Fatalf("simulate the earlier schema: %v", err)
	}
	_ = database.Close()
	reopened, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatalf("reopen an earlier direct-play schema: %v", err)
	}
	t.Cleanup(func() { _ = reopened.Close() })
	for _, column := range []struct{ table, name string }{
		{"playback_direct_play_failures", "owner_digest"}, {"media_inspections", "dv_profile"},
		{"media_inspections", "dv_level"}, {"media_inspections", "dv_compatibility"},
		{"media_inspections", "chroma_subsampling"}, {"media_inspections", "color_primaries"},
		{"media_inspections", "color_transfer"}, {"media_inspections", "color_matrix"},
		{"media_inspections", "color_range"},
	} {
		if exists, err := storage.ColumnExistsForTest(ctx, reopened, column.table, column.name); err != nil || !exists {
			t.Fatalf("%s.%s after converging = %t %v", column.table, column.name, exists, err)
		}
	}
	if err := reopened.RecordDirectPlayFailure(ctx, strings.Repeat("3", 64), strings.Repeat("4", 64),
		storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main|150|8", SizeBucket: "4k"}, "stalled",
		time.Now()); err != nil {
		t.Fatalf("record on a converged schema: %v", err)
	}
}

func TestPostgresConcurrentFailuresKeepTheAccountBounds(t *testing.T) {
	t.Parallel()
	database := openPostgresTestDatabase(t)
	ctx := context.Background()
	owner := strings.Repeat("5", 64)
	key := storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main 10|183|10", SizeBucket: "8k"}
	var group sync.WaitGroup
	errs := make(chan error, 40)
	for index := range 40 {
		group.Add(1)
		go func() {
			defer group.Done()
			errs <- database.RecordDirectPlayFailure(ctx, owner, fmt.Sprintf("%064x", index+1000), key, "stalled",
				time.Now().Add(time.Duration(index)*time.Millisecond))
		}()
	}
	group.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	devices := 0
	for index := range 40 {
		keys, err := database.ActiveDirectPlayFailures(ctx, fmt.Sprintf("%064x", index+1000), time.Now())
		if err != nil {
			t.Fatal(err)
		}
		devices += min(len(keys), 1)
	}
	if devices != storage.DirectPlayDevicesPerAccount {
		t.Fatalf("concurrent reports kept %d devices, want %d", devices, storage.DirectPlayDevicesPerAccount)
	}
}

// An administrator can clear the hardware encoders' memory without the
// devices' failures, or the reverse.
func TestPostgresDirectPlayFailureClearsAreSelectable(t *testing.T) {
	t.Parallel()
	database := openPostgresTestDatabase(t)
	ctx := context.Background()
	now := time.Now()
	device, encoder := strings.Repeat("a", 64), strings.Repeat("e", 64)
	key := storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main 10|153|10", SizeBucket: "4k"}
	record := func() {
		t.Helper()
		if err := database.RecordDirectPlayFailure(ctx, strings.Repeat("1", 64), device, key, "decode_error", now); err != nil {
			t.Fatal(err)
		}
		if err := database.RecordDirectPlayFailure(ctx, storage.EncoderMemoryOwnerDigest, encoder,
			storage.DirectPlayFailureKey{VideoCodec: "h264", ProfileLevel: "fps30|tm0|b4", SizeBucket: "4k"},
			"bitrate_overshoot", now); err != nil {
			t.Fatal(err)
		}
	}
	audit := storage.RecordAuthorizationAuditEventParams{ActorKind: "oidc_user", ActorSubjectDigest: strings.Repeat("d", 64),
		ActorRole: "admin", Action: "playback.direct_play_failures.clear", Outcome: "succeeded", RequestID: "request-1"}
	active := func(deviceKey string) int {
		t.Helper()
		keys, err := database.ActiveDirectPlayFailures(ctx, deviceKey, now)
		if err != nil {
			t.Fatal(err)
		}
		return len(keys)
	}
	record()
	// The administrator's count is the devices' failures; encoder memory is not one.
	if count, err := database.CountDirectPlayFailures(ctx, now); err != nil || count != 1 {
		t.Fatalf("count with encoder memory = %d %v", count, err)
	}
	if cleared, err := database.ClearDirectPlayFailureScope(ctx, storage.DirectPlayFailuresEncoders, audit); err != nil ||
		cleared != 1 || active(encoder) != 0 || active(device) != 1 {
		t.Fatalf("encoder clear: cleared=%d err=%v", cleared, err)
	}
	record()
	if cleared, err := database.ClearDirectPlayFailureScope(ctx, storage.DirectPlayFailuresClients, audit); err != nil ||
		cleared != 1 || active(device) != 0 || active(encoder) != 1 {
		t.Fatalf("client clear: cleared=%d err=%v", cleared, err)
	}
	if _, err := database.ClearDirectPlayFailureScope(ctx, "everything", audit); err == nil {
		t.Fatal("an unknown scope was cleared")
	}
}

// The encoder memory expires after a week; a device's failure after 30 days.
func TestPostgresEncoderMemoryExpiresSoonerThanDeviceFailures(t *testing.T) {
	t.Parallel()
	database := openPostgresTestDatabase(t)
	ctx := context.Background()
	now := time.Now()
	device, encoder := strings.Repeat("a", 64), strings.Repeat("e", 64)
	if err := database.RecordDirectPlayFailure(ctx, strings.Repeat("1", 64), device,
		storage.DirectPlayFailureKey{VideoCodec: "hevc", ProfileLevel: "main 10|153|10", SizeBucket: "4k"},
		"decode_error", now); err != nil {
		t.Fatal(err)
	}
	if err := database.RecordDirectPlayFailure(ctx, storage.EncoderMemoryOwnerDigest, encoder,
		storage.DirectPlayFailureKey{VideoCodec: "h264<vp9", ProfileLevel: "d8|sdr|c420|fps30|tm0|q24", SizeBucket: "4k"},
		"bitrate_overshoot", now); err != nil {
		t.Fatal(err)
	}
	active := func(deviceKey string, at time.Time) int {
		t.Helper()
		keys, err := database.ActiveDirectPlayFailures(ctx, deviceKey, at)
		if err != nil {
			t.Fatal(err)
		}
		return len(keys)
	}
	if active(encoder, now.Add(6*24*time.Hour)) != 1 || active(encoder, now.Add(8*24*time.Hour)) != 0 {
		t.Fatal("the encoder memory does not last exactly a week")
	}
	if active(device, now.Add(8*24*time.Hour)) != 1 || active(device, now.Add(31*24*time.Hour)) != 0 {
		t.Fatal("a device failure does not last 30 days")
	}
}
