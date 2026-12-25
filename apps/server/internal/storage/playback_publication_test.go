package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

var publicationOwner = strings.Repeat("a", 64)

// publicationSessions creates count claimed (running) sessions of one scene.
func publicationSessions(t *testing.T, database *storage.Database, library storage.Library, sceneID string, count int) []string {
	t.Helper()
	ctx := context.Background()
	graph, err := database.GetCanonicalSceneGraph(ctx, sceneID)
	if err != nil {
		t.Fatal(err)
	}
	edition := graph.Editions[0]
	presentation := edition.Presentations[0]
	rendition := presentation.Renditions[0]
	ids := make([]string, count)
	for index := range ids {
		session, err := database.CreatePlaybackSession(ctx, storage.CreatePlaybackSessionParams{
			OwnerSubjectDigest: publicationOwner, LibraryID: library.ID, SceneID: sceneID, EditionID: edition.Edition.ID,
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
		ids[index] = session.ID
	}
	return ids
}

// publicationResources is a package of a master and count-1 segments.
func publicationResources(prefix string, count int) []storage.CreatePlaybackResourceParams {
	resources := make([]storage.CreatePlaybackResourceParams, count)
	for index := range resources {
		resources[index] = storage.CreatePlaybackResourceParams{ID: fmt.Sprintf("%s-%d", prefix, index), Kind: "segment",
			SequenceNumber: index, StorageKey: fmt.Sprintf("playback/%s/%d.m4s", prefix, index),
			ContentType: "video/iso.segment", SizeBytes: int64(index + 1), ChecksumSHA256: fmt.Sprintf("%064x", index)}
	}
	resources[0].Kind, resources[0].ContentType = "master", "application/vnd.apple.mpegurl"
	resources[0].MetadataJSON = `{"openingSequence":7}`
	return resources
}

func publishedCount(t *testing.T, database *storage.Database, id string) int {
	t.Helper()
	resources, err := database.ListPlaybackResources(context.Background(), id, publicationOwner, false)
	if err != nil {
		t.Fatal(err)
	}
	return len(resources)
}

func TestPlaybackPublicationKeepsEveryRowAcrossBatches(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	id := publicationSessions(t, database, library, scenes[0].ID, 1)[0]
	want := publicationResources("a", 4500)
	// The opening rows exist already: the rest mixes known and new rows.
	if _, err := database.PublishPlaybackResources(ctx, id, want[:1500]); err != nil {
		t.Fatal(err)
	}
	want[0].StorageKey, want[0].ChecksumSHA256, want[0].SizeBytes = "playback/a/final.m3u8", strings.Repeat("f", 64), 99
	returned, err := database.CompletePlaybackSession(ctx, id, want)
	if err != nil || len(returned) != len(want) {
		t.Fatalf("complete: %d resources, %v", len(returned), err)
	}
	stored, err := database.ListPlaybackResources(ctx, id, publicationOwner, false)
	if err != nil || len(stored) != len(want) {
		t.Fatalf("list: %d resources, %v", len(stored), err)
	}
	byID := map[string]storage.PlaybackResource{}
	for _, item := range stored {
		byID[item.ID] = item
	}
	for index, item := range want {
		metadata := item.MetadataJSON
		if metadata == "" {
			metadata = "{}"
		}
		for _, got := range []storage.PlaybackResource{returned[index], byID[item.ID]} {
			if got.ID != item.ID || got.SessionID != id || got.Kind != item.Kind || got.SequenceNumber != item.SequenceNumber ||
				got.StorageKey != item.StorageKey || got.ContentType != item.ContentType || got.SizeBytes != item.SizeBytes ||
				got.ChecksumSHA256 != item.ChecksumSHA256 || got.MetadataJSON != metadata || got.CreatedAt.IsZero() {
				t.Fatalf("resource %d = %#v, want %#v", index, got, item)
			}
		}
	}
}

func TestPlaybackPublicationRejectsConflictsAndRollsBack(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	sessions := publicationSessions(t, database, library, scenes[0].ID, 2)
	id, other := sessions[0], sessions[1]
	base := publicationResources("a", 3000)
	if _, err := database.PublishPlaybackResources(ctx, id, base[:2500]); err != nil {
		t.Fatal(err)
	}
	if _, err := database.PublishPlaybackResources(ctx, other, publicationResources("b", 2)); err != nil {
		t.Fatal(err)
	}
	// Row 2400 is in a later batch than the rows before it.
	for name, change := range map[string]func([]storage.CreatePlaybackResourceParams){
		"checksum":        func(r []storage.CreatePlaybackResourceParams) { r[2400].ChecksumSHA256 = strings.Repeat("e", 64) },
		"size":            func(r []storage.CreatePlaybackResourceParams) { r[2400].SizeBytes++ },
		"storage key":     func(r []storage.CreatePlaybackResourceParams) { r[2400].StorageKey = "playback/a/other.m4s" },
		"content type":    func(r []storage.CreatePlaybackResourceParams) { r[2400].ContentType = "video/mp4" },
		"metadata":        func(r []storage.CreatePlaybackResourceParams) { r[2400].MetadataJSON = `{"a":1}` },
		"sequence":        func(r []storage.CreatePlaybackResourceParams) { r[2400].SequenceNumber = 90_000 },
		"kind":            func(r []storage.CreatePlaybackResourceParams) { r[2400].Kind = "init" },
		"master metadata": func(r []storage.CreatePlaybackResourceParams) { r[0].MetadataJSON = "{}" },
		"other session":   func(r []storage.CreatePlaybackResourceParams) { r[2900].ID = "b-1" },
		"repeated ID":     func(r []storage.CreatePlaybackResourceParams) { r[2900].ID = "a-2901" },
		"repeated number": func(r []storage.CreatePlaybackResourceParams) { r[2900].SequenceNumber = 2901 },
	} {
		changed := append([]storage.CreatePlaybackResourceParams(nil), base...)
		change(changed)
		if _, err := database.CompletePlaybackSession(ctx, id, changed); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
			t.Errorf("%s: err = %v", name, err)
		}
	}
	// A published number under a new ID breaks the unique key.
	changed := append([]storage.CreatePlaybackResourceParams(nil), base...)
	changed[2400].ID = "a-new"
	if _, err := database.CompletePlaybackSession(ctx, id, changed); err == nil {
		t.Error("a published number was published again under a new ID")
	}
	session, err := database.GetPlaybackSession(ctx, id, publicationOwner, false)
	if err != nil || session.Status != "running" || publishedCount(t, database, id) != 2500 {
		t.Fatalf("a rejected publication left changes: %q %v", session.Status, err)
	}
	if _, err := database.CompletePlaybackSession(ctx, id, base); err != nil {
		t.Fatalf("the unchanged package no longer completes: %v", err)
	}
}

func TestPlaybackPublicationRefusesEndedSessions(t *testing.T) {
	t.Parallel()
	database, dsn := storagetest.OpenDSN(t)
	library, scenes := seedEntityTestCatalog(t, database, 1)
	ctx := context.Background()
	sessions := publicationSessions(t, database, library, scenes[0].ID, 3)
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE playback_sessions SET expires_at='2020-01-01T00:00:00Z' WHERE id=$1`, sessions[0]); err != nil {
		t.Fatal(err)
	}
	if err := database.RevokePlaybackSession(ctx, sessions[1], publicationOwner, false); err != nil {
		t.Fatal(err)
	}
	canceled, cancel := context.WithCancel(ctx)
	cancel()
	for index, publishCtx := range []context.Context{ctx, ctx, canceled} {
		if _, err := database.CompletePlaybackSession(publishCtx, sessions[index],
			publicationResources(fmt.Sprint(index), 3000)); err == nil || index < 2 && !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
			t.Errorf("session %d: err = %v", index, err)
		}
	}
	var rows int
	if err := raw.QueryRow(`SELECT count(*) FROM playback_resources`).Scan(&rows); err != nil || rows != 0 {
		t.Fatalf("ended sessions kept %d rows, %v", rows, err)
	}
}

// A canceled publication that already wrote rows leaves none of them.
func TestPlaybackPublicationCanceledMidwayLeavesNothing(t *testing.T) {
	t.Parallel()
	database, dsn := storagetest.OpenDSN(t)
	library, scenes := seedEntityTestCatalog(t, database, 1)
	sessions := publicationSessions(t, database, library, scenes[0].ID, 1)
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	// An uncommitted row with the last ID blocks the publication's last insert.
	blocker, err := raw.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = blocker.Rollback() }()
	if _, err := blocker.Exec(`INSERT INTO playback_resources
		(id,session_id,kind,sequence_number,storage_key,content_type,size_bytes,checksum_sha256,created_at)
		SELECT 'a-4499',id,'caption',1,'playback/x','text/vtt',1,'','' FROM playback_sessions`); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := database.CompletePlaybackSession(ctx, sessions[0], publicationResources("a", 4500))
		done <- err
	}()
	for blocked := 0; blocked == 0; time.Sleep(10 * time.Millisecond) {
		if err := raw.QueryRow(`SELECT count(*) FROM pg_stat_activity WHERE datname=current_database()
			AND wait_event_type='Lock'`).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		select {
		case err := <-done:
			t.Fatalf("the publication ended before its last insert: %v", err)
		default:
		}
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled publication: %v", err)
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	if count := publishedCount(t, database, sessions[0]); count != 0 {
		t.Fatalf("a canceled publication left %d rows", count)
	}
	if _, err := database.CompletePlaybackSession(context.Background(), sessions[0], publicationResources("a", 4500)); err != nil {
		t.Fatalf("publish after a cancel: %v", err)
	}
}

// A title of more than 10,000 segments completes; runaway output does not.
func TestPlaybackPublicationCompletesLongTitles(t *testing.T) {
	t.Parallel()
	database, library, scenes := createEntityTestCatalog(t, 1)
	ctx := context.Background()
	id := publicationSessions(t, database, library, scenes[0].ID, 1)[0]
	resources := publicationResources("a", storage.MaxPlaybackResources+1)
	if _, err := database.CompletePlaybackSession(ctx, id, resources); !errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		t.Fatalf("runaway output: %v", err)
	}
	if _, err := database.PublishPlaybackResources(ctx, id, resources[:9_999]); err != nil {
		t.Fatal(err)
	}
	if _, err := database.CompletePlaybackSession(ctx, id, resources[:10_803]); err != nil {
		t.Fatalf("complete a 6 h title: %v", err)
	}
	session, err := database.GetPlaybackSession(ctx, id, publicationOwner, false)
	if err != nil || session.Status != "ready" || publishedCount(t, database, id) != 10_803 {
		t.Fatalf("6 h title = %q, %v", session.Status, err)
	}
}
