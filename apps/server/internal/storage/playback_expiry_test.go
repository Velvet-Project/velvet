package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"
)

// Expired packages are removed some time after a start. Until then their sessions are as good as gone: nobody can
// open them, and a start does not package them again.
func TestExpiredPlaybackSessionsCannotBeOpenedBeforeTheirRemoval(t *testing.T) {
	t.Parallel()
	database, dsn := storagetest.OpenDSN(t)
	library, scenes := seedEntityTestCatalog(t, database, 1)
	ctx := context.Background()
	sessions := publicationSessions(t, database, library, scenes[0].ID, 2)
	resources := publicationResources("expired", 3)
	if _, err := database.CompletePlaybackSession(ctx, sessions[0], resources); err != nil {
		t.Fatal(err)
	}
	if _, err := database.GetPlaybackResource(ctx, sessions[0], resources[1].ID, publicationOwner, false); err != nil {
		t.Fatalf("a live session's piece: %v", err)
	}
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	if _, err := raw.Exec(`UPDATE playback_sessions SET expires_at='2020-01-01T00:00:00Z'`); err != nil {
		t.Fatal(err)
	}
	for _, id := range sessions {
		for _, anyOwner := range []bool{false, true} {
			if _, err := database.GetPlaybackSession(ctx, id, publicationOwner, anyOwner); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
				t.Fatalf("expired session %s, any owner %v: %v", id, anyOwner, err)
			}
			if _, err := database.GetPlaybackResource(ctx, id, resources[1].ID, publicationOwner, anyOwner); !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
				t.Fatalf("piece of expired session %s, any owner %v: %v", id, anyOwner, err)
			}
			if listed, err := database.ListPlaybackResources(ctx, id, publicationOwner, anyOwner); len(listed) != 0 ||
				err != nil && !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
				t.Fatalf("list of expired session %s, any owner %v: %d, %v", id, anyOwner, len(listed), err)
			}
		}
	}
	if queued, err := database.RecoverPlaybackSessions(ctx, "", 100); err != nil || len(queued) != 0 {
		t.Fatalf("a start packages expired sessions again: %v, %v", queued, err)
	}
	expired, err := database.ListExpiredPlaybackSessions(ctx)
	if err != nil || !slices.Contains(expired, sessions[0]) || !slices.Contains(expired, sessions[1]) {
		t.Fatalf("expired sessions are not removed later: %v, %v", expired, err)
	}
}
