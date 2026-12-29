package playback

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// expiredSessionRepository holds one expired session and one to be packaged again.
type expiredSessionRepository struct {
	*blockingDeliveryRepository
	listing chan struct{} // closed once the expired sessions are asked for
	release chan struct{}
	mutex   sync.Mutex
	failing int
	deleted bool
}

func (repository *expiredSessionRepository) ListExpiredPlaybackSessions(ctx context.Context) ([]string, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if repository.failing > 0 {
		repository.failing--
		return nil, errors.New("database is away")
	}
	select {
	case <-repository.listing:
	default:
		close(repository.listing)
	}
	select {
	case <-repository.release:
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	if repository.deleted {
		return nil, nil
	}
	return []string{"expired"}, nil
}

func (repository *expiredSessionRepository) DeleteExpiredPlaybackSession(context.Context, string) error {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.deleted = true
	return nil
}

func newExpiredSessionService(t *testing.T) (*DeliveryService, *expiredSessionRepository, string) {
	t.Helper()
	root := t.TempDir()
	expired := filepath.Join(root, "playback", "expired")
	if err := os.MkdirAll(expired, 0o700); err != nil {
		t.Fatal(err)
	}
	repository := &expiredSessionRepository{blockingDeliveryRepository: &blockingDeliveryRepository{},
		listing: make(chan struct{}), release: make(chan struct{})}
	service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "/unused/ffmpeg", FFprobePath: "/unused/ffprobe",
		PersistentRoot: root, RuntimeRoot: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}
	return service, repository, expired
}

// recoverSoon fails the test when Recover waits for the removal, which these tests hold up.
func recoverSoon(t *testing.T, service *DeliveryService) {
	t.Helper()
	recovered := make(chan error, 1)
	go func() { recovered <- service.Recover(t.Context()) }()
	select {
	case err := <-recovered:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Recover waits for the removal")
	}
}

// Expired packages can be many. Recover, which the server's start waits for, does not wait for their removal, and
// it does not take until the first tick either.
func TestRecoverRemovesExpiredPackagesInTheBackground(t *testing.T) {
	service, repository, expired := newExpiredSessionService(t)
	t.Cleanup(func() { _ = service.Close() })
	recoverSoon(t, service)
	select {
	case <-repository.listing:
	case <-time.After(5 * time.Second):
		t.Fatal("the removal did not begin soon after Recover")
	}
	if _, err := os.Stat(expired); err != nil {
		t.Fatalf("Recover waited for the removal: %v", err)
	}
	close(repository.release)
	waitFor(t, "the expired package to be removed", func() bool {
		repository.mutex.Lock()
		defer repository.mutex.Unlock()
		_, err := os.Stat(expired)
		return os.IsNotExist(err) && repository.deleted
	})
}

// A stop during the removal ends it, and the next start does the rest.
func TestCloseEndsTheRemovalOfExpiredPackages(t *testing.T) {
	service, repository, expired := newExpiredSessionService(t)
	recoverSoon(t, service)
	<-repository.listing
	closed := make(chan error, 1)
	go func() { closed <- service.Close() }()
	select {
	case err := <-closed:
		if err != nil {
			t.Fatalf("a stop is no failure: %v", err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Close waited for the removal")
	}
	if _, err := os.Stat(expired); err != nil {
		t.Fatalf("a stopped removal deleted the package: %v", err)
	}
}

// A removal that fails no longer stops the start.
func TestRecoverSurvivesAFailedRemoval(t *testing.T) {
	service, repository, _ := newExpiredSessionService(t)
	repository.failing = 1
	if err := service.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	waitFor(t, "the failed removal", func() bool {
		repository.mutex.Lock()
		defer repository.mutex.Unlock()
		return repository.failing == 0
	})
	if err := service.Close(); err == nil {
		t.Fatal("the failure was lost")
	}
}

// expiredBacklogRepository lists its expired sessions in pages, as the database does, and takes long to delete one.
type expiredBacklogRepository struct {
	*blockingDeliveryRepository
	mutex  sync.Mutex
	left   []string
	lists  int
	stay   bool // A deletion changes nothing.
	delete time.Duration
}

func (repository *expiredBacklogRepository) ListExpiredPlaybackSessions(context.Context) ([]string, error) {
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	repository.lists++
	return append([]string(nil), repository.left[:min(len(repository.left), 1000)]...), nil
}

func (repository *expiredBacklogRepository) DeleteExpiredPlaybackSession(ctx context.Context, id string) error {
	select {
	case <-time.After(repository.delete):
	case <-ctx.Done():
		return ctx.Err()
	}
	repository.mutex.Lock()
	defer repository.mutex.Unlock()
	if !repository.stay {
		repository.left = slices.DeleteFunc(repository.left, func(left string) bool { return left == id })
	}
	return nil
}

// A long removal is no fault: it goes on without a pause, page after page, and a stop reports nothing. A single
// delete that hangs is one.
func TestALongRemovalOfExpiredPackagesGoesOn(t *testing.T) {
	for _, test := range []struct {
		name             string
		sessions         int
		delete, duration time.Duration
		left             int
		failed           bool
	}{
		{"slow", 4, 11 * time.Second, 45 * time.Second, 0, false},
		{"many", 2500, 40 * time.Millisecond, 101 * time.Second, 0, false},
		{"stopped", 4, 11 * time.Second, 35 * time.Second, 1, false},
		{"hanging", 2, time.Hour, 31 * time.Second, 2, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				repository := &expiredBacklogRepository{blockingDeliveryRepository: &blockingDeliveryRepository{}, delete: test.delete}
				for n := range test.sessions {
					repository.left = append(repository.left, "expired-"+strconv.Itoa(n))
				}
				service, err := NewDeliveryService(repository, DeliveryConfig{FFmpegPath: "/unused/ffmpeg",
					FFprobePath: "/unused/ffprobe", PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir()})
				if err != nil {
					t.Fatal(err)
				}
				defer func() { _ = service.Close() }()
				if err := service.Recover(t.Context()); err != nil {
					t.Fatal(err)
				}
				time.Sleep(test.duration)
				if err := service.Close(); (err != nil) != test.failed {
					t.Errorf("the stop reports %v", err)
				}
				if len(repository.left) != test.left {
					t.Errorf("%d sessions left after %s, want %d", len(repository.left), test.duration, test.left)
				}
			})
		})
	}
}

// A session that stays, because its files cannot be deleted or its deletion changes nothing, stops neither the
// others nor the pause between two rounds, and it is reported.
func TestAnExpiredSessionThatStaysDoesNotKeepTheCleanupBusy(t *testing.T) {
	for _, test := range []struct {
		name  string
		left  []string
		stay  bool
		want  []string
		error string
	}{
		{"files", []string{"stuck-1", "a", "stuck-2", "b"}, false, []string{"stuck-1", "stuck-2"}, "remove 2 expired playback packages"},
		{"nothing changes", []string{"a", "b"}, true, []string{"a", "b"}, "stay after their deletion"},
	} {
		t.Run(test.name, func(t *testing.T) {
			repository := &expiredBacklogRepository{blockingDeliveryRepository: &blockingDeliveryRepository{}, left: test.left, stay: test.stay}
			service := &DeliveryService{repository: repository, config: DeliveryConfig{PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir()}}
			service.removeFiles = func(path string) error {
				if strings.Contains(path, "stuck") {
					return errors.New("not permitted")
				}
				return os.RemoveAll(path)
			}
			ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
			defer cancel()
			if err := service.removeExpired(ctx); err == nil || !strings.Contains(err.Error(), test.error) {
				t.Errorf("reported %v", err)
			}
			if !slices.Equal(repository.left, test.want) || repository.lists != 2 {
				t.Errorf("%d sessions left after %d lists", len(repository.left), repository.lists)
			}
		})
	}
}
