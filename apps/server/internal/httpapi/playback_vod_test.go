package httpapi_test

import (
	"context"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// segmentWaiterStub answers on-demand segment waits with result, publishing
// publish into store first when set.
type segmentWaiterStub struct {
	store   *playbackSessionStoreStub
	publish *storage.PlaybackResource
	result  error
	waited  int
}

func (*segmentWaiterStub) Cancel(string) {}

func (waiter *segmentWaiterStub) AwaitSegment(context.Context, string, string) error {
	waiter.waited++
	if waiter.publish != nil {
		waiter.store.resources = append(waiter.store.resources, *waiter.publish)
	}
	return waiter.result
}

// TestOnDemandSegmentRequests maps a wait for a segment not encoded yet: the
// segment once ready, 503 with Retry-After while it is still encoding, 409
// playback_restart_required when another viewer holds the encode, and 404 for
// what is no segment.
func TestOnDemandSegmentRequests(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "playback", "session-1", "segment.m4s"), []byte("0123456789"), 0o600); err != nil {
		t.Fatal(err)
	}
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	segment := storage.PlaybackResource{ID: "segment-7", SessionID: "session-1", Kind: "segment", SequenceNumber: 8,
		StorageKey: "playback/session-1/segment.m4s", ContentType: "video/iso.segment", SizeBytes: 10,
		ChecksumSHA256: strings.Repeat("b", 64)}
	for _, test := range []struct {
		name       string
		result     error
		publish    bool
		status     int
		code       string
		retryAfter string
	}{
		{"encoded while waiting", nil, true, http.StatusOK, "", ""},
		{"still encoding", playback.ErrSegmentPending, false, http.StatusServiceUnavailable, "playback_segment_pending", "1"},
		{"another viewer's encode", playback.ErrSegmentBusy, false, http.StatusConflict, "playback_restart_required", ""},
		{"no segment", playback.ErrSegmentUnknown, false, http.StatusNotFound, "playback_not_found", ""},
		{"past the end", playback.ErrSegmentBeyondEnd, false, http.StatusNotFound, "playback_not_found", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "running",
				OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)}}
			waiter := &segmentWaiterStub{store: store, result: test.result}
			if test.publish {
				waiter.publish = &segment
			}
			routes := httpapi.NewTestHandler(t, httpapi.Dependencies{GeneratedAssetRoot: root, PlaybackSessions: store,
				PlaybackCancellation: waiter, Identity: identityResolverStub{principal: principal}}).Routes()
			response := httptest.NewRecorder()
			routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet,
				"/api/v1/playback-sessions/session-1/resources/segment-7", nil))
			if response.Code != test.status || waiter.waited != 1 ||
				(test.code != "" && !strings.Contains(response.Body.String(), test.code)) {
				t.Fatalf("= %d %s after %d waits; want %d %s", response.Code, response.Body.String(), waiter.waited,
					test.status, test.code)
			}
			if test.status == http.StatusOK && response.Body.String() != "0123456789" {
				t.Fatalf("served %q", response.Body.String())
			}
			if response.Header().Get("Retry-After") != test.retryAfter {
				t.Fatalf("Retry-After %q, want %q", response.Header().Get("Retry-After"), test.retryAfter)
			}
			if test.status == http.StatusServiceUnavailable && response.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("a pending segment answer may be cached")
			}
		})
	}
}
