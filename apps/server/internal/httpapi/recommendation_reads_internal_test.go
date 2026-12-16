package httpapi

import (
	"context"
	"sync/atomic"
	"testing"
	"testing/synctest"

	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

type blockedFavoriteReader struct {
	HomeRailsStore
	calls atomic.Int32
	ready chan struct{}
}

func (r *blockedFavoriteReader) Invoke(ctx context.Context, subject, role string, request userdata.Request) (userdata.Result, error) {
	r.calls.Add(1)
	select {
	case <-r.ready:
		return userdata.Result{EntityFavorites: []userdata.EntityFavorite{{ID: subject}}}, nil
	case <-ctx.Done():
		return userdata.Result{}, ctx.Err()
	}
}

func TestRecommendationFavoriteReadsShareOnlyConcurrentActorAndKind(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		provider := &blockedFavoriteReader{ready: make(chan struct{})}
		h := &Handler{homeRails: provider}
		read := func(subject, role, kind string) {
			result, err := h.entityFavoriteRead(t.Context(), subject, role, kind)
			if err != nil || len(result.EntityFavorites) != 1 || result.EntityFavorites[0].ID != subject {
				t.Errorf("wrong favorite response for %s: %v", subject, err)
			}
		}
		go read("alice", "user", "tags")
		go read("alice", "user", "tags")
		go read("alice", "admin", "tags")
		go read("bob", "user", "tags")
		go read("alice", "user", "studios")
		synctest.Wait()
		if provider.calls.Load() != 4 {
			t.Errorf("provider calls = %d, want 4", provider.calls.Load())
		}
		close(provider.ready)
		synctest.Wait()
		read("alice", "user", "tags")
		if provider.calls.Load() != 5 {
			t.Error("reused a completed read")
		}
	})
}
