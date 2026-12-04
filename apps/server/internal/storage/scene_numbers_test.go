package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// DeoVR's numeric id is a stored, collision-free number per
// scene, not a hash; two scenes never share one.
func TestSceneNumbersAreStableUniqueAndResolvable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	first, _, _ := fixture.addVideo(t, "one.mp4", 'a', flatInspection())
	second, _, _ := fixture.addVideo(t, "two.mp4", 'b', flatInspection())

	numbers := map[string]int64{}
	var mutex sync.Mutex
	var group sync.WaitGroup
	for _, sceneID := range []string{first, second, first, second, first} {
		group.Add(1)
		go func(sceneID string) {
			defer group.Done()
			number, err := fixture.database.EnsureSceneNumericID(ctx, sceneID)
			if err != nil {
				t.Error(err)
				return
			}
			mutex.Lock()
			defer mutex.Unlock()
			if previous, ok := numbers[sceneID]; ok && previous != number {
				t.Errorf("scene %s numbered %d and %d", sceneID, previous, number)
			}
			numbers[sceneID] = number
		}(sceneID)
	}
	group.Wait()
	if numbers[first] < 1 || numbers[second] < 1 || numbers[first] == numbers[second] {
		t.Fatalf("scene numbers = %v", numbers)
	}
	for sceneID, number := range numbers {
		resolved, err := fixture.database.ResolveSceneNumericID(ctx, number)
		if err != nil || resolved != sceneID {
			t.Fatalf("number %d resolved to %q, %v", number, resolved, err)
		}
	}
	if _, err := fixture.database.ResolveSceneNumericID(ctx, 999_999); !errors.Is(err, storage.ErrSceneNumberNotFound) {
		t.Fatalf("unknown number = %v", err)
	}
	if _, err := fixture.database.EnsureSceneNumericID(ctx, "00000000-0000-4000-8000-000000000000"); !errors.Is(err, storage.ErrSceneNotFound) {
		t.Fatalf("a missing scene was numbered: %v", err)
	}
}

// Two server processes numbering scenes at once
// never fail and never share a number; a lost race reads the winner's.
func TestSceneNumbersSurviveContentionBetweenProcesses(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	other, err := storage.Open(ctx, fixture.config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = other.Close() })
	scenes := make([]string, 0, 8)
	for index := range 8 {
		scene, _, _ := fixture.addVideo(t, fmt.Sprintf("scene-%d.mp4", index), "0123456789abcdef"[index],
			flatInspection())
		scenes = append(scenes, scene)
	}
	var mutex sync.Mutex
	numbers := map[string]int64{}
	var group sync.WaitGroup
	for _, database := range []*storage.Database{fixture.database, other} {
		for _, sceneID := range scenes {
			group.Add(1)
			go func(database *storage.Database, sceneID string) {
				defer group.Done()
				number, err := database.EnsureSceneNumericID(ctx, sceneID)
				if err != nil {
					t.Errorf("numbering %s failed under contention: %v", sceneID, err)
					return
				}
				mutex.Lock()
				defer mutex.Unlock()
				if previous, ok := numbers[sceneID]; ok && previous != number {
					t.Errorf("scene %s numbered %d and %d", sceneID, previous, number)
				}
				numbers[sceneID] = number
			}(database, sceneID)
		}
	}
	group.Wait()
	seen := map[int64]string{}
	for sceneID, number := range numbers {
		if holder, taken := seen[number]; taken {
			t.Fatalf("scenes %s and %s share number %d", holder, sceneID, number)
		}
		seen[number] = sceneID
	}
	if len(numbers) != len(scenes) {
		t.Fatalf("numbered %d of %d scenes", len(numbers), len(scenes))
	}
}

// An error that is not contention (here every
// insert breaks a CHECK constraint, as a read-only database would refuse it)
// fails at once and never blocks another caller.
func TestSceneNumbersFailFastOnAPermanentError(t *testing.T) {
	ctx := context.Background()
	fixture := newSeekVideoFixture(t)
	first, _, _ := fixture.addVideo(t, "one.mp4", 'a', flatInspection())
	second, _, _ := fixture.addVideo(t, "two.mp4", 'b', flatInspection())
	raw, err := sql.Open("pgx", fixture.config.DSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	for _, statement := range []string{
		`DROP TABLE scene_numeric_ids`,
		`CREATE TABLE scene_numeric_ids (numeric_id BIGINT PRIMARY KEY CHECK (numeric_id < 0),
			scene_id VARCHAR(36) NOT NULL UNIQUE, created_at VARCHAR(35) NOT NULL)`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	started := time.Now()
	var group sync.WaitGroup
	errs := make([]error, 2)
	for index, sceneID := range []string{first, second} {
		group.Add(1)
		go func(index int, sceneID string) {
			defer group.Done()
			_, errs[index] = fixture.database.EnsureSceneNumericID(ctx, sceneID)
		}(index, sceneID)
	}
	group.Wait()
	if errs[0] == nil || errs[1] == nil {
		t.Fatalf("a permanent error was not reported: %v", errs)
	}
	if elapsed := time.Since(started); elapsed > 2*time.Second {
		t.Fatalf("permanent errors were retried for %s", elapsed)
	}
}
