package storage_test

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Queue order and drain aging, on PostgreSQL: they need
// VELVET_TEST_POSTGRES_DSN or VELVET_TEST_POSTGRES_ADMIN_DSN.

// Compacting a scene's requests keeps its oldest request, so a pass that
// stops after compacting leaves the scene ahead of scenes queued after it,
// also when every request was queued at the same time (a tag batch queues
// many scenes with one timestamp).
func TestVRCompactionKeepsTheScenesPlace(t *testing.T) {
	t.Parallel()
	database := openVRDatabase(t)
	ctx := context.Background()
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR queue place"})
	if err != nil {
		t.Fatal(err)
	}
	source := createVRSource(t, database, library.ID, "scenes", true)
	files := scanVRFixtures(t, database, library.ID, source.ID,
		vrFixture{path: "first.mp4", width: 7680, height: 3840}, vrFixture{path: "second.mp4", width: 7680, height: 3840})
	first, second := files["first.mp4"].sceneID, files["second.mp4"].sceneID
	shared := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).Format(time.RFC3339Nano)
	for _, sceneID := range []string{first, second, first, first} {
		if err := database.ExecForTest(ctx, `INSERT INTO vr_reevaluation_queue (scene_id, library_id, queued_at)
			VALUES (?, ?, ?)`, sceneID, library.ID, shared); err != nil {
			t.Fatal(err)
		}
	}
	if err := database.CompactQueuedVRScenesForTest(ctx, first); err != nil {
		t.Fatal(err)
	}
	var count int
	var kept int64
	var queuedAt string
	if err := database.QueryRowForTest(ctx, `SELECT COUNT(*), MAX(seq), MIN(queued_at) FROM vr_reevaluation_queue
		WHERE scene_id = ?`, []any{first}, &count, &kept, &queuedAt); err != nil {
		t.Fatal(err)
	}
	var oldest int64
	if err := database.QueryRowForTest(ctx, `SELECT MIN(seq) FROM vr_reevaluation_queue`, nil, &oldest); err != nil {
		t.Fatal(err)
	}
	if count != 1 || kept != oldest || queuedAt != shared {
		t.Fatalf("kept %d requests, seq %d (oldest %d), queued at %s", count, kept, oldest, queuedAt)
	}
	var head string
	if err := database.QueryRowForTest(ctx, `SELECT scene_id FROM vr_reevaluation_queue ORDER BY queued_at, seq LIMIT 1`,
		nil, &head); err != nil {
		t.Fatal(err)
	}
	if head != first {
		t.Fatal("compaction moved the scene behind a scene queued after it")
	}
}

// Once the oldest request has waited long enough, a drain pass waits a
// bounded time for a writer that holds the VR layout lock, instead of
// yielding at once, and decides after the writer commits.
func TestVRAgedQueueWaitsForTheWriter(t *testing.T) {
	for _, aged := range []bool{false, true} {
		name := "fresh queue yields"
		if aged {
			name = "aged queue waits"
		}
		t.Run(name, func(t *testing.T) {
			database := openVRDatabase(t)
			ctx := context.Background()
			library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "VR aging"})
			if err != nil {
				t.Fatal(err)
			}
			source := createVRSource(t, database, library.ID, "scenes", true)
			scanned := scanVRFixtures(t, database, library.ID, source.ID,
				vrFixture{path: "scene.mp4", width: 7680, height: 3840})["scene.mp4"]
			resetToLegacyFlat(t, database, scanned)
			dryRunID, _ := dryRunVR(t, database, library.ID)
			if err := database.QueueVRReevaluationForTest(ctx, scanned.sceneID); err != nil {
				t.Fatal(err)
			}
			if aged {
				defer storage.SetVRDrainAgeLimitForTest(0)()
			}
			var drained <-chan error
			taken := -1
			var once sync.Once
			restore := storage.SetVRChangeAfterPresentationLockForTest(func(string) {
				once.Do(func() {
					drained = background(func() error {
						var err error
						taken, err = database.ReevaluateQueuedVRScenes(ctx, 1)
						return err
					})
					time.Sleep(300 * time.Millisecond)
				})
			})
			defer restore()
			if applied := applyVR(t, database, library.ID, dryRunID); applied.Changed != 1 {
				t.Fatalf("apply = %#v", applied)
			}
			if err, finished := within(drained, 10*time.Second); !finished || err != nil {
				t.Fatalf("drain finished %t: %v", finished, err)
			}
			want := 0
			if aged {
				want = 1
			}
			if taken != want {
				t.Fatalf("drain took %d scenes, want %d", taken, want)
			}
		})
	}
}
