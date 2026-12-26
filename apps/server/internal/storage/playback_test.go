package storage_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPlaybackSessionPublishesOnlyOpaqueResourcesAndCanBeRevoked(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	verifyPlaybackResourcePublication(t, database, library, scenes[0].ID)
}

func verifyPlaybackResourcePublication(t *testing.T, database *storage.Database, library storage.Library, sceneID string) {
	t.Helper()
	ctx := context.Background()
	graph, err := database.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil {
		t.Fatalf("get playback graph: %v", err)
	}
	edition := graph.Editions[0]
	presentation := edition.Presentations[0]
	rendition := presentation.Renditions[0]
	locationID := ""
playable:
	for _, candidateEdition := range graph.Editions {
		for _, candidatePresentation := range candidateEdition.Presentations {
			for _, candidateRendition := range candidatePresentation.Renditions {
				for _, location := range candidateRendition.Availability.AvailableLocations {
					source, err := database.GetLibrarySource(ctx, location.SourceID)
					if err == nil && source.Enabled && source.Kind == storage.LibrarySourceKindFilesystem && location.Available {
						edition, presentation, rendition = candidateEdition, candidatePresentation, candidateRendition
						locationID = location.ID
						break playable
					}
				}
			}
		}
	}
	if locationID == "" {
		t.Fatal("fixture has no playable location")
	}
	session, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{
		OwnerSubjectDigest: strings.Repeat("a", 64),
		LibraryID:          library.ID, SceneID: sceneID, EditionID: edition.Edition.ID,
		PresentationID: presentation.Presentation.ID, RenditionID: rendition.Rendition.ID,
		BlobID: rendition.Rendition.BlobID, SelectedLocationID: locationID,
		Intent: "direct", RenditionWidth: rendition.Rendition.Width,
		RenditionHeight: rendition.Rendition.Height, Lifetime: time.Hour,
		Executor: "vaapi", CapabilityKey: "vaapi-tuple", ExecutorDevice: "/dev/dri/renderD128",
	})
	if err != nil {
		t.Fatalf("create playback session: %v", err)
	}
	work, err := database.ClaimPlaybackSession(ctx, session.ID)
	if err != nil || len(work.Locations) < 1 || work.Session.Status != "running" ||
		work.Session.RenditionWidth != rendition.Rendition.Width ||
		work.Session.RenditionHeight != rendition.Rendition.Height {
		t.Fatalf("claim playback session: work=%#v err=%v", work, err)
	}
	// The planner reads the same locations to find a copied start's keyframe.
	if located, err := database.PlaybackSourceLocations(ctx, library.ID, rendition.Rendition.BlobID,
		locationID); err != nil || !reflect.DeepEqual(located, work.Locations) {
		t.Fatalf("playback source locations = %#v, %v; want %#v", located, err, work.Locations)
	}
	if located, err := database.PlaybackSourceLocations(ctx, library.ID,
		"00000000-0000-4000-8000-000000000000", ""); err != nil ||
		len(located) != 0 {
		t.Fatalf("locations of a missing blob = %#v, %v", located, err)
	}
	// After a stalled GPU the session row names the executor that
	// actually serves it.
	if err := database.SetPlaybackSessionExecutor(ctx, session.ID, "software"); err != nil {
		t.Fatalf("record software executor: %v", err)
	}
	if fellBack, err := database.GetPlaybackSession(ctx, session.ID, strings.Repeat("a", 64), false); err != nil ||
		fellBack.Executor != "software" || fellBack.ExecutorDevice != "" || fellBack.CapabilityKey != "vaapi-tuple" {
		t.Fatalf("session after the software fallback = %#v, %v", fellBack, err)
	}
	if err := database.SetPlaybackSessionExecutor(ctx, "missing-session", "software"); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("recorded an executor for a missing session: %v", err)
	}
	// A late software fallback records its capped plan.
	capped := `{"intent":"transcode","video":{"action":"transcode","sourceCodec":"hevc","outputCodec":"h264"},"outputLevel":"5.1"}`
	if err := database.SetPlaybackSessionSoftwarePlan(ctx, session.ID, capped); err != nil {
		t.Fatalf("record software plan: %v", err)
	}
	if fellBack, err := database.GetPlaybackSession(ctx, session.ID, strings.Repeat("a", 64), false); err != nil ||
		fellBack.Executor != "software" || fellBack.ExecutorDevice != "" || fellBack.StreamPlanJSON != capped {
		t.Fatalf("session after the capped software fallback = %#v, %v", fellBack, err)
	}
	if err := database.SetPlaybackSessionSoftwarePlan(ctx, session.ID, "not json"); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("recorded an invalid plan: %v", err)
	}
	// A tone map in place of Main10 records its plan and keeps the executor.
	toneMapped := `{"intent":"transcode","video":{"action":"transcode","sourceCodec":"hevc","outputCodec":"hevc"},"toneMapHdr":true}`
	if err := database.SetPlaybackSessionStreamPlan(ctx, session.ID, toneMapped); err != nil {
		t.Fatalf("record stream plan: %v", err)
	}
	if recorded, err := database.GetPlaybackSession(ctx, session.ID, strings.Repeat("a", 64), false); err != nil ||
		recorded.Executor != "software" || recorded.StreamPlanJSON != toneMapped {
		t.Fatalf("session after the tone map = %#v, %v", recorded, err)
	}
	if err := database.SetPlaybackSessionStreamPlan(ctx, session.ID, "not json"); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("recorded an invalid stream plan: %v", err)
	}
	// A session that must be replaced keeps its client-visible code.
	restart, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{
		OwnerSubjectDigest: strings.Repeat("a", 64), LibraryID: library.ID, SceneID: sceneID,
		EditionID: edition.Edition.ID, PresentationID: presentation.Presentation.ID,
		RenditionID: rendition.Rendition.ID, BlobID: rendition.Rendition.BlobID, SelectedLocationID: locationID,
		Intent: "transcode", Executor: "vaapi", ExecutorDevice: "/dev/dri/renderD128", Lifetime: time.Hour,
		StartPositionMS: 1_800_000,
	})
	if err != nil {
		t.Fatalf("create restart session: %v", err)
	}
	if _, err := database.ClaimPlaybackSession(ctx, restart.ID); err != nil {
		t.Fatalf("claim restart session: %v", err)
	}
	if err := database.FailPlaybackSessionWithCode(ctx, restart.ID, "playback_restart_required"); err != nil {
		t.Fatalf("fail with a code: %v", err)
	}
	if failed, err := database.GetPlaybackSession(ctx, restart.ID, strings.Repeat("a", 64), false); err != nil ||
		failed.Status != "failed" || failed.FailureCode != "playback_restart_required" ||
		failed.StartPositionMS != 1_800_000 {
		t.Fatalf("restart session = %#v, %v", failed, err)
	}
	if err := database.FailPlaybackSessionWithCode(ctx, restart.ID, "playback_restart_required"); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("failed an already failed session again: %v", err)
	}
	// A failed session without resources can be claimed again; the code goes.
	if reclaimed, err := database.ClaimPlaybackSession(ctx, restart.ID); err != nil || reclaimed.Session.FailureCode != "" {
		t.Fatalf("reclaimed session = %#v, %v", reclaimed.Session, err)
	}
	segmentDigest := sha256.Sum256([]byte(session.ID))
	initial := []storage.CreatePlaybackResourceParams{
		{ID: session.ID, Kind: "master", SequenceNumber: 0,
			StorageKey: "playback/session/master.m3u8", ContentType: "application/vnd.apple.mpegurl",
			SizeBytes: 64, ChecksumSHA256: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"},
		{ID: hex.EncodeToString(segmentDigest[:16]), Kind: "segment", SequenceNumber: 1,
			StorageKey: "playback/session/segment.m4s", ContentType: "video/iso.segment",
			SizeBytes: 128, ChecksumSHA256: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"},
		{ID: hex.EncodeToString(segmentDigest[16:]), Kind: "iframe_manifest", SequenceNumber: 0,
			StorageKey: "playback/session/iframes.m3u8", ContentType: "application/vnd.apple.mpegurl",
			SizeBytes: 32, ChecksumSHA256: strings.Repeat("e", 64)},
	}
	resources, err := database.PublishPlaybackResources(ctx, session.ID, initial)
	if err != nil {
		t.Fatalf("publish first segments: %v", err)
	}
	if _, err := database.PublishPlaybackResources(ctx, session.ID, initial); err != nil {
		t.Fatalf("idempotent publication: %v", err)
	}
	live, err := database.GetPlaybackSession(ctx, session.ID, strings.Repeat("a", 64), false)
	if err != nil || live.Status != "running" {
		t.Fatalf("early publication completed the encoder: %#v %v", live, err)
	}
	if _, err := database.GetPlaybackResource(ctx, session.ID, initial[1].ID, strings.Repeat("a", 64), false); err != nil {
		t.Fatalf("first complete segment unavailable while encoder runs: %v", err)
	}
	if _, err := database.GetPlaybackResource(ctx, session.ID, initial[1].ID, strings.Repeat("b", 64), false); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("live segment leaked to another owner: %v", err)
	}
	initial[0].StorageKey = "playback/session/master-final.m3u8"
	mutated := append([]storage.CreatePlaybackResourceParams(nil), initial...)
	mutated[1].ChecksumSHA256 = strings.Repeat("d", 64)
	if _, err := database.PublishPlaybackResources(ctx, session.ID, mutated); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("an already published immutable segment was replaceable: %v", err)
	}
	initial[0].ChecksumSHA256 = strings.Repeat("c", 64)
	// The I-frame playlist grows with the media playlist.
	initial[2].StorageKey, initial[2].SizeBytes, initial[2].ChecksumSHA256 =
		"playback/session/iframes-final.m3u8", 48, strings.Repeat("f", 64)
	resources, err = database.CompletePlaybackSession(ctx, session.ID, initial)
	if err != nil || len(resources) != 3 {
		t.Fatalf("complete playback session: resources=%#v err=%v", resources, err)
	}
	resource, err := database.GetPlaybackResource(ctx, session.ID, resources[1].ID,
		strings.Repeat("a", 64), false)
	if err != nil || resource.StorageKey == "" || resource.Kind != "segment" {
		t.Fatalf("get playback resource: resource=%#v err=%v", resource, err)
	}
	if iframe, err := database.GetPlaybackResource(ctx, session.ID, initial[2].ID, strings.Repeat("a", 64), false); err != nil ||
		iframe.StorageKey != "playback/session/iframes-final.m3u8" || iframe.ChecksumSHA256 != strings.Repeat("f", 64) {
		t.Fatalf("I-frame manifest revision = %#v, %v", iframe, err)
	}
	if _, err := database.GetPlaybackResource(ctx, session.ID, resources[1].ID,
		strings.Repeat("b", 64), false); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("another owner read the playback resource: %v", err)
	}
	cutoff := time.Now().Add(time.Minute)
	if ids, err := database.ListRetiredPlaybackPackages(ctx, cutoff); err != nil || slices.Contains(ids, session.ID) || slices.Contains(ids, restart.ID) {
		t.Fatalf("ready or retryable package retired: %v %v", ids, err)
	}
	if err := database.RevokePlaybackSession(ctx, session.ID, strings.Repeat("b", 64), false); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("another owner must not revoke the playback session: %v", err)
	}
	if err := database.RevokePlaybackSession(ctx, session.ID, strings.Repeat("a", 64), false); err != nil {
		t.Fatalf("revoke playback session: %v", err)
	}
	if ids, err := database.ListRetiredPlaybackPackages(ctx, cutoff); err != nil || !slices.Contains(ids, session.ID) {
		t.Fatalf("revoked package not retired: %v %v", ids, err)
	}
	if _, err := database.GetPlaybackResource(ctx, session.ID, resources[1].ID,
		strings.Repeat("a", 64), false); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("revoked resource remained available: %v", err)
	}
}

func TestPlaybackActivityIsOwnerScopedOrderedIdempotentAndRevocationBound(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
	if err != nil {
		t.Fatal(err)
	}
	edition := graph.Editions[0]
	presentation := edition.Presentations[0]
	rendition := presentation.Renditions[0]
	owner := strings.Repeat("a", 64)
	session, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{
		OwnerSubjectDigest: owner, LibraryID: library.ID, SceneID: scenes[0].ID, EditionID: edition.Edition.ID,
		PresentationID: presentation.Presentation.ID, RenditionID: rendition.Rendition.ID,
		BlobID: rendition.Rendition.BlobID, SelectedLocationID: rendition.Availability.AvailableLocations[0].ID,
		Intent: "direct", Lifetime: time.Hour,
	})
	if err != nil {
		t.Fatal(err)
	}
	started := storage.PlaybackActivityInput{EventID: "11111111-1111-4111-8111-111111111111", Sequence: 1,
		Kind: "started", PositionMS: 1200, DurationMS: 10_000, PlaybackRate: 1}
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, strings.Repeat("b", 64), false, started); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("cross-owner update: %v", err)
	}
	first, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, started)
	if err != nil || first.Sequence != 1 {
		t.Fatalf("start: %#v %v", first, err)
	}
	retry, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, started)
	if err != nil || retry.EventID != first.EventID {
		t.Fatalf("idempotent retry: %#v %v", retry, err)
	}
	invalid := started
	invalid.EventID = "22222222-2222-4222-8222-222222222222"
	invalid.Sequence = 3
	invalid.Kind = "progress"
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, invalid); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("out-of-order update: %v", err)
	}
	progress := invalid
	progress.Sequence = 2
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, progress); err != nil {
		t.Fatal(err)
	}
	stopped := progress
	stopped.EventID = "33333333-3333-4333-8333-333333333333"
	stopped.Sequence = 3
	stopped.Kind = "stopped"
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, stopped); err != nil {
		t.Fatal(err)
	}
	restarted := stopped
	restarted.EventID = "44444444-4444-4444-8444-444444444444"
	restarted.Sequence = 4
	restarted.Kind = "started"
	restarted.PositionMS = 0
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, restarted); err != nil {
		t.Fatalf("restart after stopped tail: %v", err)
	}
	if err := database.RevokePlaybackSession(ctx, session.ID, owner, false); err != nil {
		t.Fatal(err)
	}
	afterRevoke := restarted
	afterRevoke.EventID = "55555555-5555-4555-8555-555555555555"
	afterRevoke.Sequence = 5
	afterRevoke.Kind = "progress"
	if _, err := database.RecordPlaybackActivity(ctx, session.ID, owner, false, afterRevoke); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		t.Fatalf("revoked session accepted activity: %v", err)
	}
}

func TestInterruptedProgressiveSessionsFailClosedInsteadOfReplacingPublishedSegments(t *testing.T) {
	t.Parallel()
	for _, recovery := range []string{"shutdown", "restart"} {
		t.Run(recovery, func(t *testing.T) {
			database, library, scenes := createEntityTestCatalog(t, 1)
			ctx := context.Background()
			graph, err := database.GetCanonicalSceneGraph(ctx, scenes[0].ID)
			if err != nil {
				t.Fatal(err)
			}
			edition := graph.Editions[0]
			presentation := edition.Presentations[0]
			rendition := presentation.Renditions[0]
			owner := strings.Repeat("a", 64)
			session, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{
				OwnerSubjectDigest: owner, LibraryID: library.ID, SceneID: scenes[0].ID, EditionID: edition.Edition.ID,
				PresentationID: presentation.Presentation.ID, RenditionID: rendition.Rendition.ID,
				BlobID: rendition.Rendition.BlobID, SelectedLocationID: rendition.Availability.AvailableLocations[0].ID,
				Intent: "direct", Lifetime: time.Hour,
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := database.ClaimPlaybackSession(ctx, session.ID); err != nil {
				t.Fatal(err)
			}
			resources := []storage.CreatePlaybackResourceParams{{ID: "first-segment", Kind: "segment", SequenceNumber: 1,
				StorageKey: "playback/session/first.m4s", ContentType: "video/iso.segment", SizeBytes: 12, ChecksumSHA256: strings.Repeat("b", 64)}}
			if _, err := database.PublishPlaybackResources(ctx, session.ID, resources); err != nil {
				t.Fatal(err)
			}
			if ids, err := database.ListRetiredPlaybackPackages(ctx, time.Now().Add(time.Minute)); err != nil || slices.Contains(ids, session.ID) {
				t.Fatalf("running session retired: %v %v", ids, err)
			}
			if recovery == "shutdown" {
				err = database.ResetPlaybackSession(ctx, session.ID)
			} else {
				_, err = database.RecoverPlaybackSessions(ctx, "", 100)
			}
			if err != nil {
				t.Fatal(err)
			}
			current, err := database.GetPlaybackSession(ctx, session.ID, owner, false)
			// The code tells the client to continue in a new session.
			if err != nil || current.Status != "failed" || current.FailureCode != "playback_restart_required" {
				t.Fatalf("interrupted published session = %q %q, %v", current.Status, current.FailureCode, err)
			}
			if _, err := database.ClaimPlaybackSession(ctx, session.ID); err == nil {
				t.Fatal("a published interrupted session was reclaimable")
			}
			if ids, err := database.ListRetiredPlaybackPackages(ctx, time.Now().Add(-time.Minute)); err != nil || slices.Contains(ids, session.ID) {
				t.Fatalf("ignored retirement grace: %v %v", ids, err)
			}
			if ids, err := database.ListRetiredPlaybackPackages(ctx, time.Now().Add(time.Minute)); err != nil || !slices.Contains(ids, session.ID) {
				t.Fatalf("failed session retained: %v %v", ids, err)
			}
			if _, err := database.GetPlaybackResource(ctx, session.ID, resources[0].ID, owner, false); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
				t.Fatalf("interrupted resource remained readable: %v", err)
			}
		})
	}
}
