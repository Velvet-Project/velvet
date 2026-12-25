package httpapi_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// scriptedPolicies answers each lookup with next, or the default policy.
type scriptedPolicies struct {
	httpapi.ClientPolicyStore
	next func(context.Context, storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error)
}

func (policies *scriptedPolicies) ResolveClientPolicy(ctx context.Context,
	input storage.ClientPolicyContext) (storage.EffectiveClientPolicy, error) {
	policy := storage.DefaultClientPolicy(input.Environment, time.Now())
	policy.Rules.ExternalPlaybackAllowed = true
	policy.Rules.InteractiveDevicesAllowed = true
	if policies.next == nil {
		return policy, nil
	}
	return policies.next(ctx, policy)
}

func denyStreaming(_ context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
	policy.Rules.AllowedRenditionClasses = nil
	return policy, nil
}

type abortFixture struct {
	t        *testing.T
	policies *scriptedPolicies
	store    *playbackSessionStoreStub
	delivery *playbackCancellationStub
	server   *httptest.Server
	handled  chan struct{}
}

const abortSegment = "/api/v1/playback-sessions/session-abort/resources/segment"

// newAbortFixture serves one ready session over a real connection, so that
// a client that leaves cancels its request the way net/http does.
func newAbortFixture(t *testing.T) *abortFixture {
	t.Helper()
	owner := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "viewer", Roles: []string{"user"}}
	root := t.TempDir()
	for _, name := range []string{"segment.m4s", "master.m3u8"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte("#EXTM3U media"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	fixture := &abortFixture{t: t, policies: &scriptedPolicies{}, delivery: &playbackCancellationStub{},
		handled: make(chan struct{}, 8),
		store: &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-abort", Status: "ready",
			LibraryID: "library", OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(owner)},
			resources: []storage.PlaybackResource{
				{ID: "segment", SessionID: "session-abort", Kind: "segment", StorageKey: "segment.m4s",
					ContentType: "video/iso.segment", ChecksumSHA256: strings.Repeat("a", 64), SizeBytes: 13},
				{ID: "master", SessionID: "session-abort", Kind: "master", StorageKey: "master.m3u8",
					ContentType: "application/vnd.apple.mpegurl", ChecksumSHA256: strings.Repeat("b", 64), SizeBytes: 13},
			}}}
	routes := httpapi.NewTestHandler(t, httpapi.Dependencies{PlaybackSessions: fixture.store, GeneratedAssetRoot: root,
		ClientPolicies: fixture.policies, PlaybackCancellation: fixture.delivery,
		Identity: identityResolverStub{principal: owner}}).Routes()
	fixture.server = httptest.NewServer(http.HandlerFunc(func(response http.ResponseWriter, request *http.Request) {
		defer func() { fixture.handled <- struct{}{} }()
		routes.ServeHTTP(response, request)
	}))
	t.Cleanup(fixture.server.Close)
	return fixture
}

func (fixture *abortFixture) request(ctx context.Context, method, path string) (int, string, error) {
	body := io.Reader(nil)
	if method == http.MethodPost {
		body = strings.NewReader(`{"eventId":"00000000-0000-4000-8000-000000000001","sequence":1,"kind":"progress",` +
			`"positionMs":1,"durationMs":2,"playbackRate":1,"reason":""}`)
	}
	request, err := http.NewRequestWithContext(ctx, method, fixture.server.URL+path, body)
	if err != nil {
		fixture.t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		return 0, "", err
	}
	defer response.Body.Close()
	payload, err := io.ReadAll(response.Body)
	return response.StatusCode, string(payload), err
}

// get answers a request whose client waits for it.
func (fixture *abortFixture) get(path string) (int, string) {
	fixture.t.Helper()
	status, body, err := fixture.request(context.Background(), http.MethodGet, path)
	if err != nil {
		fixture.t.Fatal(err)
	}
	<-fixture.handled
	return status, body
}

// abort leaves while the policy lookup runs. The lookup then ends with
// answer, or as the database ends it: with the request's own cancellation.
func (fixture *abortFixture) abort(method, path string,
	answer func(context.Context, storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error)) {
	fixture.t.Helper()
	ctx, leave := context.WithCancel(context.Background())
	defer leave()
	fixture.policies.next = func(lookup context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
		leave()
		select {
		case <-lookup.Done():
		case <-time.After(10 * time.Second):
			return policy, errors.New("the request was not canceled")
		}
		if answer != nil {
			return answer(lookup, policy)
		}
		return storage.EffectiveClientPolicy{}, fmt.Errorf("list client policy scopes: %w", lookup.Err())
	}
	if status, _, err := fixture.request(ctx, method, path); err == nil {
		fixture.t.Fatalf("the aborted request was answered: %d", status)
	}
	<-fixture.handled
	fixture.policies.next = nil
}

func (fixture *abortFixture) ended() bool {
	return fixture.store.revoked || fixture.delivery.cancelled != ""
}

func TestAbortedPolicyLookupKeepsThePlaybackSession(t *testing.T) {
	for _, target := range []struct{ name, method, path string }{
		{"segment", http.MethodGet, abortSegment},
		{"master", http.MethodGet, "/api/v1/playback-sessions/session-abort/master.m3u8"},
		{"session", http.MethodGet, "/api/v1/playback-sessions/session-abort"},
		{"activity", http.MethodPost, "/api/v1/playback-sessions/session-abort/activity"},
	} {
		t.Run(target.name, func(t *testing.T) {
			fixture := newAbortFixture(t)
			fixture.abort(target.method, target.path, nil)
			if fixture.ended() {
				t.Fatal("an aborted request ended the viewer's session")
			}
			if status, body := fixture.get(abortSegment); status != http.StatusOK || body != "#EXTM3U media" {
				t.Fatalf("the next segment: %d %q", status, body)
			}
		})
	}
}

func TestAbortedRequestsCannotKeepADeniedPlaybackSession(t *testing.T) {
	t.Run("denied while the client leaves", func(t *testing.T) {
		fixture := newAbortFixture(t)
		fixture.abort(http.MethodGet, abortSegment, denyStreaming)
		if !fixture.store.revoked || fixture.delivery.cancelled != "session-abort" {
			t.Fatal("a denial did not end the session of a client that left")
		}
	})
	t.Run("denied at the next request", func(t *testing.T) {
		fixture := newAbortFixture(t)
		for range 3 {
			fixture.abort(http.MethodGet, abortSegment, nil)
		}
		fixture.policies.next = denyStreaming
		if status, body := fixture.get(abortSegment); status != http.StatusForbidden ||
			!strings.Contains(body, "playback_revoked_by_policy") {
			t.Fatalf("denied segment: %d %s", status, body)
		}
		if !fixture.store.revoked || fixture.delivery.cancelled != "session-abort" {
			t.Fatal("a denial did not end the session")
		}
		fixture.policies.next = nil
		if status, _ := fixture.get(abortSegment); status != http.StatusNotFound {
			t.Fatalf("the revoked session still answers: %d", status)
		}
	})
}

// A lookup that fails while its client waits fails closed: nothing is
// served and the session ends.
func TestFailedPolicyLookupServesNothingAndEndsThePlaybackSession(t *testing.T) {
	for name, failure := range map[string]error{
		"database error": errors.New("policy store unavailable"),
		"timeout":        context.DeadlineExceeded,
		// Canceled, but not by this request's client.
		"canceled elsewhere": context.Canceled,
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newAbortFixture(t)
			fixture.policies.next = func(context.Context, storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
				return storage.EffectiveClientPolicy{}, failure
			}
			if status, body := fixture.get(abortSegment); status != http.StatusServiceUnavailable ||
				!strings.Contains(body, "client_policy_unavailable") || strings.Contains(body, "#EXTM3U") {
				t.Fatalf("failed lookup: %d %s", status, body)
			}
			if !fixture.store.revoked || fixture.delivery.cancelled != "session-abort" {
				t.Fatal("a failed lookup did not end the session")
			}
		})
	}
}

// A graceful shutdown does not cancel requests: a lookup it finds running
// still decides.
func TestShutdownLetsARunningPolicyLookupDecide(t *testing.T) {
	for name, test := range map[string]struct {
		failure error
		status  int
		ended   bool
	}{
		"allowed": {nil, http.StatusOK, false},
		"failed":  {errors.New("sql: database is closed"), http.StatusServiceUnavailable, true},
	} {
		t.Run(name, func(t *testing.T) {
			fixture := newAbortFixture(t)
			stopped := make(chan error, 1)
			fixture.policies.next = func(lookup context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
				closing := make(chan struct{})
				fixture.server.Config.RegisterOnShutdown(func() { close(closing) })
				go func() { stopped <- fixture.server.Config.Shutdown(context.Background()) }()
				<-closing
				if lookup.Err() != nil {
					return storage.EffectiveClientPolicy{}, lookup.Err()
				}
				return policy, test.failure
			}
			if status, body := fixture.get(abortSegment); status != test.status {
				t.Fatalf("segment during shutdown: %d %s", status, body)
			}
			if err := <-stopped; err != nil {
				t.Fatal(err)
			}
			if fixture.ended() != test.ended {
				t.Fatalf("session ended: %t", fixture.ended())
			}
		})
	}
}

func canceledRequest(routes http.Handler, path string) *httptest.ResponseRecorder {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	recorder := httptest.NewRecorder()
	routes.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, path, nil).WithContext(ctx))
	return recorder
}

// lookupAborted answers as the database does when the client left.
func lookupAborted(ctx context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
	if ctx.Err() != nil {
		return storage.EffectiveClientPolicy{}, fmt.Errorf("list client policy scopes: %w", ctx.Err())
	}
	return policy, nil
}

func TestAbortedRequestKeepsATimedActionLink(t *testing.T) {
	now := time.Now().UTC()
	policies := &scriptedPolicies{}
	_, routes := timedActionLinkFixture(t, "https://velvet.example", &now, func(deps *httpapi.Dependencies) {
		deps.ClientPolicies = policies
	})
	_, body := mintTimedActionLink(t, routes, "script")
	policies.next = lookupAborted
	if aborted := canceledRequest(routes, strings.TrimPrefix(body["url"], "https://velvet.example")); aborted.Code == http.StatusOK {
		t.Fatal("an undecided policy served the script")
	}
	if script := fetchTimedActionLink(routes, body["url"], nil); script.Code != http.StatusOK {
		t.Fatalf("an aborted request ended the device link: %d", script.Code)
	}
	policies.next = func(_ context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
		policy.Rules.InteractiveDevicesAllowed = false
		return policy, nil
	}
	canceledRequest(routes, strings.TrimPrefix(body["url"], "https://velvet.example"))
	policies.next = nil
	if script := fetchTimedActionLink(routes, body["url"], nil); script.Code != http.StatusNotFound {
		t.Fatalf("a denied device link outlived an aborted request: %d", script.Code)
	}
}

func TestAbortedRequestKeepsAnExternalPlaybackGrant(t *testing.T) {
	policies := &scriptedPolicies{}
	host := externalPlayerFixture(t, "", func(deps *httpapi.Dependencies, _ *storage.Database) {
		deps.ClientPolicies = policies
	})
	routes := host.handler.Routes()
	launch := httptest.NewRecorder()
	routes.ServeHTTP(launch, httptest.NewRequest(http.MethodPost, "/api/v1/scenes/"+host.sceneID+"/external-playback",
		strings.NewReader(`{"targetId":"org.example.fixture-player"}`)))
	var granted struct{ LaunchURL string }
	if err := json.Unmarshal(launch.Body.Bytes(), &granted); err != nil || launch.Code != http.StatusCreated {
		t.Fatalf("launch: %d %s", launch.Code, launch.Body.String())
	}
	parsed, err := url.Parse(strings.TrimPrefix(granted.LaunchURL, "fixtureplayer://"))
	if err != nil {
		t.Fatal(err)
	}
	media := strings.TrimSuffix(parsed.Path, "video.json") + "media.mp4"
	read := func() int {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, media, nil))
		return response.Code
	}
	// The client leaves before the plugin list is read, then during the policy lookup.
	canceledRequest(routes, media)
	if status := read(); status != http.StatusOK {
		t.Fatalf("an aborted request ended the grant: %d", status)
	}
	ctx, leave := context.WithCancel(context.Background())
	policies.next = func(lookup context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
		leave()
		return lookupAborted(lookup, policy)
	}
	routes.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, media, nil).WithContext(ctx))
	policies.next = nil
	if status := read(); status != http.StatusOK {
		t.Fatalf("an aborted policy lookup ended the grant: %d", status)
	}
	ctx, leave = context.WithCancel(context.Background())
	policies.next = func(lookup context.Context, policy storage.EffectiveClientPolicy) (storage.EffectiveClientPolicy, error) {
		leave()
		return denyStreaming(lookup, policy)
	}
	routes.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, media, nil).WithContext(ctx))
	policies.next = nil
	if status := read(); status != http.StatusNotFound {
		t.Fatalf("a denied grant outlived an aborted request: %d", status)
	}
}
