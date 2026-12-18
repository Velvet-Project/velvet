package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// stagedSessionStore answers the first session read with the stub's session
// and every later one with later and its resources.
type stagedSessionStore struct {
	*playbackSessionStoreStub
	mu             sync.Mutex
	reads          int
	later          storage.PlaybackSession
	laterResources []storage.PlaybackResource
}

func (store *stagedSessionStore) GetPlaybackSession(ctx context.Context, id, owner string,
	allowAny bool) (storage.PlaybackSession, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	store.reads++
	if store.reads > 1 {
		return store.later, nil
	}
	return store.playbackSessionStoreStub.GetPlaybackSession(ctx, id, owner, allowAny)
}

func (store *stagedSessionStore) ListPlaybackResources(context.Context, string, string,
	bool) ([]storage.PlaybackResource, error) {
	store.mu.Lock()
	defer store.mu.Unlock()
	return store.laterResources, nil
}

// masterWaiterStub hands out ready and counts watches and releases.
type masterWaiterStub struct {
	ready             chan struct{}
	watched, released int
}

func (*masterWaiterStub) Cancel(string) {}

func (waiter *masterWaiterStub) WatchMaster(string) (<-chan struct{}, func()) {
	waiter.watched++
	return waiter.ready, func() { waiter.released++ }
}

// TestPlaybackMasterWaitHoldsUntilTheFirstPublication: with wait=1 a master
// request that would answer 425 waits for the session's signal, then answers
// as without it: the master once published, 409 once failed, 425 after the
// hold. Without wait=1 it answers at once.
func TestPlaybackMasterWaitHoldsUntilTheFirstPublication(t *testing.T) {
	restore := httpapi.SetPlaybackMasterWaitForTest(300 * time.Millisecond)
	defer restore()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "playback", "session-1", "master.m3u8"), []byte("#EXTM3U\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	owner := httpapi.PrincipalIdentityDigest(principal)
	master := storage.PlaybackResource{ID: "master-1", SessionID: "session-1", Kind: "master", MetadataJSON: `{"openingSequence":175}`,
		StorageKey: "playback/session-1/master.m3u8", ContentType: "application/vnd.apple.mpegurl", SizeBytes: 8,
		ChecksumSHA256: strings.Repeat("a", 64)}
	t.Run("retained GET hints only published media and distinguishes VOD from EVENT", func(t *testing.T) {
		store := &playbackSessionStoreStub{
			session: storage.PlaybackSession{ID: "session-1", Intent: "transcode", Status: "running", OwnerSubjectDigest: owner},
			resources: []storage.PlaybackResource{master,
				{ID: "initial", Kind: "segment", SequenceNumber: 1, SizeBytes: 4096},
				{ID: "resumed", Kind: "segment", SequenceNumber: 175, SizeBytes: 4096}},
		}
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: root, PlaybackSessions: store, Identity: identityResolverStub{principal: principal}}).Routes()
		check := func(method, vod, segment string) {
			t.Helper()
			r := httptest.NewRecorder()
			routes.ServeHTTP(r, httptest.NewRequest(method, "/api/v1/playback-sessions/session-1/master.m3u8", nil))
			if r.Code != 200 || r.Header().Get("Velvet-Playback-Vod") != vod || r.Header().Get("Velvet-Playback-Segment") != segment {
				t.Fatalf("%s status %d hints %v", method, r.Code, r.Header())
			}
		}
		check("GET", "1", "resumed")
		check("HEAD", "", "")
		store.resources = store.resources[:2]
		check("GET", "1", "")
		store.resources[0].MetadataJSON = "{}"
		check("GET", "", "initial")
	})
	for _, test := range []struct {
		name, query, later string
		signal             bool
		status             int
		code               string
		waited             bool
	}{
		{"published while waiting", "?wait=1", "running", true, http.StatusOK, "", true},
		{"failed while waiting", "?wait=1", "failed", true, http.StatusConflict, "playback_failed", true},
		{"still preparing after the hold", "?wait=1", "pending", false, http.StatusTooEarly, "playback_preparing", true},
		{"no hold without wait=1", "", "running", true, http.StatusTooEarly, "playback_preparing", false},
		{"no hold for another value", "?wait=0", "running", true, http.StatusTooEarly, "playback_preparing", false},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &stagedSessionStore{playbackSessionStoreStub: &playbackSessionStoreStub{
				session: storage.PlaybackSession{ID: "session-1", Status: "pending", OwnerSubjectDigest: owner}},
				later: storage.PlaybackSession{ID: "session-1", Status: test.later, Intent: "transcode", OwnerSubjectDigest: owner},
				laterResources: []storage.PlaybackResource{master,
					{ID: "init", Kind: "init", SizeBytes: 500},
					{ID: "earlier", Kind: "segment", SequenceNumber: 1, SizeBytes: 4096},
					{ID: "first", Kind: "segment", SequenceNumber: 175, SizeBytes: 4096},
					{ID: "later", Kind: "segment", SequenceNumber: 2, SizeBytes: 4096},
				}}
			waiter := &masterWaiterStub{ready: make(chan struct{})}
			routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: root, PlaybackSessions: store,
				PlaybackCancellation: waiter, Identity: identityResolverStub{principal: principal}}).Routes()
			if test.signal {
				timer := time.AfterFunc(100*time.Millisecond, func() { close(waiter.ready) })
				defer timer.Stop()
			}
			started := time.Now()
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
				"/api/v1/playback-sessions/session-1/master.m3u8"+test.query, nil))
			elapsed := time.Since(started)
			if response.Code != test.status || (test.code != "" && !strings.Contains(response.Body.String(), test.code)) {
				t.Fatalf("= %d %s; want %d %s", response.Code, response.Body.String(), test.status, test.code)
			}
			initID, segmentID := response.Header().Get("Velvet-Playback-Init"), response.Header().Get("Velvet-Playback-Segment")
			if test.status == http.StatusOK {
				if initID != "init" || segmentID != "first" {
					t.Fatalf("unexpected playback hints %q %q", initID, segmentID)
				}
			} else if initID != "" || segmentID != "" {
				t.Fatal("hinted unpublished media")
			}
			if test.status == http.StatusOK && response.Body.String() != "#EXTM3U\n" {
				t.Fatalf("served %q", response.Body.String())
			}
			if test.status == http.StatusTooEarly && response.Header().Get("Retry-After") != "1" {
				t.Fatal("425 without Retry-After")
			}
			if test.waited != (waiter.watched == 1 && waiter.released == 1 && elapsed >= 90*time.Millisecond) {
				t.Fatalf("waited %s after %d watches and %d releases", elapsed, waiter.watched, waiter.released)
			}
			if elapsed > 2*time.Second {
				t.Fatalf("held %s", elapsed)
			}
		})
	}
}

// TestPlaybackMasterWaitEndsWithTheRequest: a held request whose client
// leaves returns at once with the 425 it held.
func TestPlaybackMasterWaitEndsWithTheRequest(t *testing.T) {
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "pending",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
	waiter := &masterWaiterStub{ready: make(chan struct{})}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: t.TempDir(), PlaybackSessions: store,
		PlaybackCancellation: waiter, Identity: identityResolverStub{principal: principal}}).Routes()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	started := time.Now()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(http.MethodHead,
		"/api/v1/playback-sessions/session-1/master.m3u8?wait=1", nil).WithContext(ctx))
	if elapsed := time.Since(started); elapsed > 5*time.Second || response.Code != http.StatusTooEarly ||
		response.Header().Get("Retry-After") != "1" || waiter.released != 1 {
		t.Fatalf("after %s: %d %v %q, %d releases", elapsed, response.Code, response.Header(), response.Body.String(),
			waiter.released)
	}
}
