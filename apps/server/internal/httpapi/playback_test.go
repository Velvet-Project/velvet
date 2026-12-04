package httpapi_test

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type playbackCapabilityStub struct {
	capabilities []generatedassets.Capability
	err          error
}

type playbackSessionStoreStub struct {
	session   storage.PlaybackSession
	resources []storage.PlaybackResource
	original  storage.OriginalMediaLocation
	revoked   bool
	owner     string
	allowAny  bool
	activity  storage.PlaybackActivity
}

func (stub *playbackSessionStoreStub) GetPlaybackActivity(_ context.Context, _ string, owner string,
	allowAny bool) (storage.PlaybackActivity, error) {
	if stub.revoked || (!allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest) {
		return storage.PlaybackActivity{}, storage.ErrPlaybackSessionNotFound
	}
	return stub.activity, nil
}

func (stub *playbackSessionStoreStub) RecordPlaybackActivity(_ context.Context, _ string, owner string,
	allowAny bool, input storage.PlaybackActivityInput) (storage.PlaybackActivity, error) {
	if stub.revoked || (!allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest) {
		return storage.PlaybackActivity{}, storage.ErrPlaybackSessionNotFound
	}
	stub.activity = storage.PlaybackActivity{EventID: input.EventID, Sequence: input.Sequence, Kind: input.Kind,
		PositionMS: input.PositionMS, DurationMS: input.DurationMS, PlaybackRate: input.PlaybackRate,
		LoopStartMS: input.LoopStartMS, LoopEndMS: input.LoopEndMS, Reason: input.Reason}
	return stub.activity, nil
}

type playbackCancellationStub struct{ cancelled string }

func (stub *playbackCancellationStub) Cancel(id string) { stub.cancelled = id }

func (stub *playbackSessionStoreStub) GetPlaybackSession(_ context.Context, _ string, owner string,
	allowAny bool) (storage.PlaybackSession, error) {
	if stub.revoked || (!allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest) {
		return storage.PlaybackSession{}, storage.ErrPlaybackSessionNotFound
	}
	return stub.session, nil
}

func (stub *playbackSessionStoreStub) GetPlaybackResource(_ context.Context, sessionID,
	resourceID, owner string, allowAny bool) (storage.PlaybackResource, error) {
	if stub.revoked || (!allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest) {
		return storage.PlaybackResource{}, storage.ErrPlaybackSessionNotFound
	}
	for _, resource := range stub.resources {
		if resource.SessionID == sessionID && resource.ID == resourceID {
			return resource, nil
		}
	}
	return storage.PlaybackResource{}, storage.ErrPlaybackSessionNotFound
}

func (stub *playbackSessionStoreStub) ListPlaybackResources(_ context.Context, _ string, owner string,
	allowAny bool) ([]storage.PlaybackResource, error) {
	if stub.revoked || (!allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest) {
		return nil, storage.ErrPlaybackSessionNotFound
	}
	return stub.resources, nil
}

func (stub *playbackSessionStoreStub) RevokePlaybackSession(_ context.Context, _ string, owner string, allowAny bool) error {
	if stub.revoked {
		return storage.ErrPlaybackSessionNotFound
	}
	if !allowAny && stub.session.OwnerSubjectDigest != "" && owner != stub.session.OwnerSubjectDigest {
		return storage.ErrPlaybackSessionNotFound
	}
	stub.revoked = true
	stub.owner = owner
	stub.allowAny = allowAny
	return nil
}

func TestPlaybackSessionRevocationIsScopedToTheAuthenticatedOwner(t *testing.T) {
	ownerSubject := "user-owner"
	ownerDigest := httpapi.PrincipalIdentityDigest(httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject})
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{
		ID:                 "session-owned",
		Status:             "ready",
		OwnerSubjectDigest: ownerDigest,
	}}

	otherUser := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "user-other", Roles: []string{"user"},
		}},
	})
	denied := httptest.NewRecorder()
	otherUser.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodDelete,
		"/api/v1/playback-sessions/session-owned", nil))
	if denied.Code != http.StatusNotFound || store.revoked {
		t.Fatalf("another user revoked the session: code=%d revoked=%t", denied.Code, store.revoked)
	}

	owner := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject, Roles: []string{"user"},
		}},
	})
	revoked := httptest.NewRecorder()
	owner.Routes().ServeHTTP(revoked, httptest.NewRequest(http.MethodDelete,
		"/api/v1/playback-sessions/session-owned", nil))
	if revoked.Code != http.StatusNoContent || !store.revoked || store.allowAny || store.owner != store.session.OwnerSubjectDigest {
		t.Fatalf("owner revocation failed: code=%d revoked=%t allowAny=%t owner=%q",
			revoked.Code, store.revoked, store.allowAny, store.owner)
	}
}

func TestPlaybackSessionOwnerDigestSeparatesIssuers(t *testing.T) {
	subject := "shared-subject"
	issuerA := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer-a.example",
		Subject: subject, Roles: []string{"user"}}
	issuerB := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer-b.example",
		Subject: subject, Roles: []string{"user"}}
	device := httpapi.Principal{Kind: httpapi.PrincipalDeviceToken, Subject: subject}
	if httpapi.PrincipalIdentityDigest(issuerA) == httpapi.PrincipalIdentityDigest(issuerB) ||
		httpapi.PrincipalIdentityDigest(issuerA) == httpapi.PrincipalIdentityDigest(device) ||
		httpapi.PrincipalAdmissionKey(issuerA) == httpapi.PrincipalAdmissionKey(issuerB) {
		t.Fatal("principals that share a subject string were not kept distinct")
	}
	legacy := sha256.Sum256([]byte(subject))
	if httpapi.PrincipalIdentityDigest(issuerA) == hex.EncodeToString(legacy[:]) {
		t.Fatal("qualified owner digest collapsed to the subject-only digest")
	}

	store := &playbackSessionStoreStub{session: storage.PlaybackSession{
		ID: "session-qualified", Status: "ready",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(issuerA),
	}}
	otherIssuer := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity:         identityResolverStub{principal: issuerB},
	})
	denied := httptest.NewRecorder()
	otherIssuer.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodDelete,
		"/api/v1/playback-sessions/session-qualified", nil))
	if denied.Code != http.StatusNotFound || store.revoked {
		t.Fatalf("other issuer revoked the session: code=%d revoked=%t", denied.Code, store.revoked)
	}

	owner := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity:         identityResolverStub{principal: issuerA},
	})
	revoked := httptest.NewRecorder()
	owner.Routes().ServeHTTP(revoked, httptest.NewRequest(http.MethodDelete,
		"/api/v1/playback-sessions/session-qualified", nil))
	if revoked.Code != http.StatusNoContent || !store.revoked || store.allowAny ||
		store.owner != store.session.OwnerSubjectDigest {
		t.Fatalf("owner revocation failed: code=%d revoked=%t allowAny=%t owner=%q",
			revoked.Code, store.revoked, store.allowAny, store.owner)
	}
}

func TestPlaybackActivityUsesTheOwnerScopedPublicSeam(t *testing.T) {
	ownerSubject := "user-owner"
	ownerDigest := httpapi.PrincipalIdentityDigest(httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject})
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-owned", Status: "ready",
		OwnerSubjectDigest: ownerDigest}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject, Roles: []string{"user"},
		}},
	})
	body := `{"eventId":"11111111-1111-4111-8111-111111111111","sequence":1,"kind":"started","positionMs":1200,"durationMs":10000,"playbackRate":1,"reason":"play"}`
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodPost,
		"/api/v1/playback-sessions/session-owned/activity", strings.NewReader(body)))
	if response.Code != http.StatusOK || store.activity.Sequence != 1 || store.activity.Kind != "started" {
		t.Fatalf("record activity: code=%d body=%s activity=%#v", response.Code, response.Body.String(), store.activity)
	}
	manifest := httptest.NewRecorder()
	handler.Routes().ServeHTTP(manifest, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-owned", nil))
	if manifest.Code != http.StatusOK || !strings.Contains(manifest.Body.String(), `"activity"`) {
		t.Fatalf("activity did not reconnect through manifest: code=%d body=%s", manifest.Code, manifest.Body.String())
	}
}

func TestPlaybackSessionManifestExposesOnlyOwnerScopedTimedActionResources(t *testing.T) {
	ownerSubject := "interactive-owner"
	ownerDigest := httpapi.PrincipalIdentityDigest(httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject})
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-interactive", Status: "running",
		OwnerSubjectDigest: ownerDigest}, resources: []storage.PlaybackResource{
		{ID: "master-resource", SessionID: "session-interactive", Kind: "master"},
		{ID: "script-resource", SessionID: "session-interactive", Kind: "timed_action",
			ContentType: "application/prs.funscript+json", ChecksumSHA256: strings.Repeat("a", 64), SizeBytes: 123,
			MetadataJSON: `{"assetId":"00000000-0000-4000-8000-000000000052","axis":"stroke","bindingOffsetMs":125,"parserVersion":"funscript-v1","detectedVersion":"1.0"}`},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject, Roles: []string{"user"},
		}},
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-interactive", nil))
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(),
		`"axis":"stroke","url":"/api/v1/playback-sessions/session-interactive/resources/script-resource"`) ||
		strings.Contains(response.Body.String(), "storageKey") {
		t.Fatalf("timed-action manifest is not safe and usable: %d %s", response.Code, response.Body.String())
	}

	other := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "other", Roles: []string{"user"},
		}},
	})
	denied := httptest.NewRecorder()
	other.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-interactive", nil))
	if denied.Code != http.StatusNotFound {
		t.Fatalf("another user discovered timed actions: %d %s", denied.Code, denied.Body.String())
	}
}

func TestPlaybackSessionHidesAndDeniesTimedActionsWhenServerPolicyDisablesInteractiveDevices(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	allowed := false
	if _, err := database.UpsertClientPolicyScope(ctx, "production", "device_class", "xr",
		storage.ClientPolicyPatch{InteractiveDevicesAllowed: &allowed}, 0); err != nil {
		t.Fatal(err)
	}
	ownerSubject := "xr-owner"
	ownerDigest := httpapi.PrincipalIdentityDigest(httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject})
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "script.json"), []byte(`{"actions":[]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-xr", Status: "ready",
		LibraryID: "library-xr", OwnerSubjectDigest: ownerDigest}, resources: []storage.PlaybackResource{{
		ID: "script", SessionID: "session-xr", Kind: "timed_action", StorageKey: "script.json",
		ContentType: "application/prs.funscript+json", ChecksumSHA256: strings.Repeat("a", 64), SizeBytes: 14,
		MetadataJSON: `{"assetId":"00000000-0000-4000-8000-000000000052","axis":"stroke","parserVersion":"funscript-v1"}`,
	}}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions:   store,
		ClientPolicies:     database,
		GeneratedAssetRoot: root,
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: ownerSubject, Roles: []string{"user"},
		}},
	})
	manifestRequest := httptest.NewRequest(http.MethodGet, "/api/v1/playback-sessions/session-xr", nil)
	manifestRequest.Header.Set("Velvet-Device-Class", "xr")
	manifest := httptest.NewRecorder()
	handler.Routes().ServeHTTP(manifest, manifestRequest)
	if manifest.Code != http.StatusOK || !strings.Contains(manifest.Body.String(), `"timedActions":[]`) {
		t.Fatalf("disabled interactive resources leaked through manifest: %d %s", manifest.Code, manifest.Body.String())
	}
	resourceRequest := httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-xr/resources/script", nil)
	resourceRequest.Header.Set("Velvet-Device-Class", "xr")
	resource := httptest.NewRecorder()
	handler.Routes().ServeHTTP(resource, resourceRequest)
	if resource.Code != http.StatusForbidden ||
		!strings.Contains(resource.Body.String(), "interactive_devices_disabled_by_policy") {
		t.Fatalf("disabled interactive resource was served: %d %s", resource.Code, resource.Body.String())
	}
}

func (stub *playbackSessionStoreStub) ResolveRenditionOriginal(context.Context, string,
	string) (storage.OriginalMediaLocation, error) {
	if stub.original.SourceRoot == "" {
		return storage.OriginalMediaLocation{}, storage.ErrPlaybackSessionNotFound
	}
	return stub.original, nil
}

// A request can lose its context after storage lookup but before ServeContent
// probes the playlist length. The response must not call the package broken.
type cancelBeforeManifestWrite struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (writer cancelBeforeManifestWrite) SetWriteDeadline(time.Time) error {
	writer.cancel()
	return nil
}

type playbackMasterLookupFailure struct {
	*playbackSessionStoreStub
}

func (store playbackMasterLookupFailure) ListPlaybackResources(context.Context, string, string, bool) ([]storage.PlaybackResource, error) {
	return nil, fmt.Errorf("read private-media-name: %w", syscall.EIO)
}

func TestPlaybackMasterLogsLookupFailureWithoutIdentifiers(t *testing.T) {
	var logBytes bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBytes, &slog.HandlerOptions{Level: slog.LevelError})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	store := playbackMasterLookupFailure{&playbackSessionStoreStub{
		session: storage.PlaybackSession{ID: "private-session-id", Status: "running"},
	}}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		GeneratedAssetRoot: t.TempDir(),
		PlaybackSessions:   store,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "viewer", Roles: []string{"user"}}},
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/private-session-id/master.m3u8", nil))
	if response.Code != http.StatusInternalServerError {
		t.Fatalf("master lookup failure returned %d: %s", response.Code, response.Body.String())
	}
	var entry map[string]any
	if err := json.Unmarshal(logBytes.Bytes(), &entry); err != nil {
		t.Fatalf("invalid failure log: %q (%v)", logBytes.String(), err)
	}
	if entry["error"] != syscall.EIO.Error() || entry["operation"] != "list resources" ||
		strings.Contains(logBytes.String(), "private-") {
		t.Fatalf("unexpected failure log: %s", logBytes.String())
	}
}

func TestOpaquePlaybackResourcesConformForAuthHeadRangesConditionalsAndRevocation(t *testing.T) {
	root := t.TempDir()
	segment := []byte("0123456789")
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatalf("create playback fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "playback", "session-1", "master.m3u8"), []byte("#EXTM3U\n"), 0o600); err != nil {
		t.Fatalf("write master fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(root, "playback", "session-1", "segment.m4s"), segment, 0o600); err != nil {
		t.Fatalf("write segment fixture: %v", err)
	}
	originalHash := sha256.Sum256([]byte("original"))
	ownerDigest := httpapi.PrincipalIdentityDigest(httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1"})
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "ready",
		OwnerSubjectDigest: ownerDigest},
		original: storage.OriginalMediaLocation{SourceRoot: root, RelativePath: "original.mp4", SizeBytes: 8, SHA256: hex.EncodeToString(originalHash[:])},
		resources: []storage.PlaybackResource{
			{ID: "master-1", SessionID: "session-1", Kind: "master", StorageKey: "playback/session-1/master.m3u8",
				ContentType: "application/vnd.apple.mpegurl", SizeBytes: 8, ChecksumSHA256: strings.Repeat("a", 64)},
			{ID: "segment-1", SessionID: "session-1", Kind: "segment", StorageKey: "playback/session-1/segment.m4s",
				ContentType: "video/iso.segment", SizeBytes: int64(len(segment)), ChecksumSHA256: strings.Repeat("b", 64)},
		}}
	if err := os.WriteFile(filepath.Join(root, "original.mp4"), []byte("original"), 0o600); err != nil {
		t.Fatalf("write original fixture: %v", err)
	}
	user := httpapi.NewTestHandler(t, httpapi.Dependencies{
		GeneratedAssetRoot: root,
		PlaybackSessions:   store,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "user-1", Roles: []string{"user"}}},
	})

	store.session.Status = "running"
	savedResources := store.resources
	store.resources = nil
	preparing := httptest.NewRecorder()
	user.Routes().ServeHTTP(preparing, httptest.NewRequest(http.MethodHead,
		"/api/v1/playback-sessions/session-1/master.m3u8", nil))
	if preparing.Code != http.StatusTooEarly {
		t.Fatalf("empty live package returned %d", preparing.Code)
	}
	store.resources = savedResources
	head := httptest.NewRecorder()
	user.Routes().ServeHTTP(head, httptest.NewRequest(http.MethodHead,
		"/api/v1/playback-sessions/session-1/master.m3u8", nil))
	if head.Code != http.StatusOK || head.Body.Len() != 0 || head.Header().Get("Content-Length") != "8" ||
		head.Header().Get("Content-Type") != "application/vnd.apple.mpegurl" {
		t.Fatalf("unexpected HEAD response: code=%d headers=%v body=%q", head.Code, head.Header(), head.Body.String())
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	master := cancelBeforeManifestWrite{ResponseRecorder: httptest.NewRecorder(), cancel: cancel}
	user.Routes().ServeHTTP(master, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/master.m3u8", nil).WithContext(ctx))
	if master.Code != http.StatusOK || master.Body.String() != "#EXTM3U\n" {
		t.Fatalf("GET after ready HEAD returned %d: %q", master.Code, master.Body.String())
	}

	rangeRequest := httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-1", nil)
	rangeRequest.Header.Set("Range", "bytes=2-5")
	ranged := httptest.NewRecorder()
	user.Routes().ServeHTTP(ranged, rangeRequest)
	if ranged.Code != http.StatusPartialContent || ranged.Body.String() != "2345" ||
		ranged.Header().Get("Content-Range") != "bytes 2-5/10" {
		t.Fatalf("unexpected range response: code=%d headers=%v body=%q", ranged.Code, ranged.Header(), ranged.Body.String())
	}

	conditionalRequest := httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-1", nil)
	conditionalRequest.Header.Set("If-None-Match", `"`+strings.Repeat("b", 64)+`"`)
	conditional := httptest.NewRecorder()
	user.Routes().ServeHTTP(conditional, conditionalRequest)
	if conditional.Code != http.StatusNotModified || conditional.Body.Len() != 0 {
		t.Fatalf("unexpected conditional response: code=%d body=%q", conditional.Code, conditional.Body.String())
	}
	otherUser := httpapi.NewTestHandler(t, httpapi.Dependencies{
		GeneratedAssetRoot: root,
		PlaybackSessions:   store,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "user-2", Roles: []string{"user"}}},
	})
	otherResource := httptest.NewRecorder()
	otherUser.Routes().ServeHTTP(otherResource, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-1", nil))
	if otherResource.Code != http.StatusNotFound {
		t.Fatalf("another user received the playback resource: %d", otherResource.Code)
	}

	userOriginal := httptest.NewRecorder()
	user.Routes().ServeHTTP(userOriginal, httptest.NewRequest(http.MethodGet,
		"/api/v1/scenes/scene-1/renditions/rendition-1/original", nil))
	if userOriginal.Code != http.StatusForbidden {
		t.Fatalf("ordinary catalog user received original-download authority: %d", userOriginal.Code)
	}
	scopedUser := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions:   store,
		Audit:              acceptingAuditStore{},
		GeneratedAssetRoot: root,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "download-user", Roles: []string{"user"}, Scopes: []string{"media:download"}}},
	})
	scopedOriginal := httptest.NewRecorder()
	scopedUser.Routes().ServeHTTP(scopedOriginal, httptest.NewRequest(http.MethodGet,
		"/api/v1/scenes/scene-1/renditions/rendition-1/original", nil))
	if scopedOriginal.Code != http.StatusOK || scopedOriginal.Body.String() != "original" {
		t.Fatalf("OIDC user role and media:download scope were not honored: %d %q", scopedOriginal.Code, scopedOriginal.Body.String())
	}
	unmappedScopedUser := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions:   store,
		Audit:              acceptingAuditStore{},
		GeneratedAssetRoot: root,
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "unmapped-download-user", Scopes: []string{"media:download"}}},
	})
	unmappedScopedOriginal := httptest.NewRecorder()
	unmappedScopedUser.Routes().ServeHTTP(unmappedScopedOriginal, httptest.NewRequest(http.MethodGet,
		"/api/v1/scenes/scene-1/renditions/rendition-1/original", nil))
	if unmappedScopedOriginal.Code != http.StatusForbidden {
		t.Fatalf("OIDC media:download scope without a role received original-download authority: %d", unmappedScopedOriginal.Code)
	}

	cancellation := &playbackCancellationStub{}
	admin := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions:     store,
		PlaybackCancellation: cancellation,
		Audit:                acceptingAuditStore{},
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "admin-1", Roles: []string{"admin"}}},
		GeneratedAssetRoot: root,
	})
	original := httptest.NewRecorder()
	admin.Routes().ServeHTTP(original, httptest.NewRequest(http.MethodGet,
		"/api/v1/scenes/scene-1/renditions/rendition-1/original", nil))
	if original.Code != http.StatusOK || original.Body.String() != "original" ||
		original.Header().Get("Content-Disposition") != "attachment" {
		t.Fatalf("authorized original download failed: code=%d headers=%v body=%q",
			original.Code, original.Header(), original.Body.String())
	}
	contentETag := `"` + hex.EncodeToString(originalHash[:]) + `"`
	if original.Header().Get("ETag") != contentETag {
		t.Fatalf("original download lacks a content-bound resume validator: %q", original.Header().Get("ETag"))
	}
	for _, test := range []struct {
		validator string
		code      int
		body      string
	}{
		{contentETag, http.StatusPartialContent, "igi"},
		{`"obsolete-content"`, http.StatusOK, "original"},
	} {
		request := httptest.NewRequest(http.MethodGet, "/api/v1/scenes/scene-1/renditions/rendition-1/original", nil)
		request.Header.Set("Range", "bytes=2-4")
		request.Header.Set("If-Range", test.validator)
		resumed := httptest.NewRecorder()
		admin.Routes().ServeHTTP(resumed, request)
		if resumed.Code != test.code || resumed.Body.String() != test.body {
			t.Fatalf("resume validator %q: %d %q", test.validator, resumed.Code, resumed.Body.String())
		}
	}
	revoked := httptest.NewRecorder()
	admin.Routes().ServeHTTP(revoked, httptest.NewRequest(http.MethodDelete,
		"/api/v1/playback-sessions/session-1", nil))
	if revoked.Code != http.StatusNoContent || !store.revoked || cancellation.cancelled != "session-1" {
		t.Fatalf("playback revocation failed: code=%d revoked=%t cancelled=%q",
			revoked.Code, store.revoked, cancellation.cancelled)
	}
	if !store.allowAny || len(store.owner) != 64 {
		t.Fatalf("administrator revocation did not carry the ownership policy: allowAny=%t owner=%q", store.allowAny, store.owner)
	}
	afterRevoke := httptest.NewRecorder()
	user.Routes().ServeHTTP(afterRevoke, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-1", nil))
	if afterRevoke.Code != http.StatusNotFound {
		t.Fatalf("revoked playback resource remained available: %d", afterRevoke.Code)
	}

	unauthenticated := httpapi.NewTestHandler(t, httpapi.Dependencies{
		PlaybackSessions: store,
		Identity:         identityResolverStub{err: httpapi.ErrUnauthenticated},
	})
	denied := httptest.NewRecorder()
	unauthenticated.Routes().ServeHTTP(denied, httptest.NewRequest(http.MethodGet,
		"/api/v1/playback-sessions/session-1/resources/segment-1", nil))
	if denied.Code != http.StatusUnauthorized {
		t.Fatalf("unauthorized playback response: %d", denied.Code)
	}
}

func (stub playbackCapabilityStub) GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error) {
	return stub.capabilities, stub.err
}

// planPlayback posts body to scene-1's playback-plans route as a signed-in
// user, planning over graph with the given accelerator capabilities.
func planPlayback(t *testing.T, graph storage.CanonicalSceneGraph, capabilities playbackCapabilityStub, body string) *httptest.ResponseRecorder {
	t.Helper()
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"},
		}},
		Scenes:          canonicalSceneStoreStub{graph: graph},
		PlaybackPlanner: playback.New(canonicalSceneStoreStub{graph: graph}, capabilities),
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response,
		httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body)))
	return response
}

// expectPlan requires a 200 plan whose body contains every wanted fragment
// and none of the forbidden ones.
func expectPlan(t *testing.T, response *httptest.ResponseRecorder, label string, wanted, forbidden []string) {
	t.Helper()
	if response.Code != http.StatusOK {
		t.Fatalf("%s: expected 200, got %d: %s", label, response.Code, response.Body.String())
	}
	encoded := response.Body.String()
	for _, fragment := range wanted {
		if !strings.Contains(encoded, fragment) {
			t.Fatalf("%s: plan omitted %s: %s", label, fragment, encoded)
		}
	}
	for _, fragment := range forbidden {
		if strings.Contains(encoded, fragment) {
			t.Fatalf("%s: plan contains %q: %s", label, fragment, encoded)
		}
	}
}

// flatPlanRequest asks for the flat presentation as a 1080p H.264 client
// that allows remux and transcode.
const flatPlanRequest = `{"presentationId":"presentation-flat","capabilities":{"containers":["mp4"],
	"videoCodecs":["h264"],"audioCodecs":["aac"],"maxWidth":1920,"maxHeight":1080,
	"maxBitrate":10000000,"projections":["rectilinear"],"stereoLayouts":["mono"],
	"vrViewModes":[],"preferredSourceIds":[],"allowRemux":true,"allowTranscode":true}}`

func TestPlaybackPlanPublicSeamSelectsExplainableVRViewportAndPreferredReplica(t *testing.T) {
	response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{capabilities: []generatedassets.Capability{{
		Key: "nvidia-device-transcode", Backend: "nvidia", Operation: "transcode", Packaged: true,
		Visible: true, Usable: true, Healthy: true, Eligible: true,
	}}}, `{
		"editionId":"edition-main",
		"presentationId":"presentation-vr",
		"capabilities":{
			"containers":["mp4"],"videoCodecs":["hevc"],"audioCodecs":["aac"],
			"maxWidth":4096,"maxHeight":4096,"maxBitrate":30000000,
			"projections":["equirectangular_180"],"stereoLayouts":["side_by_side"],
			"vrViewModes":["viewport_2d"],"preferredSourceIds":["source-near"],
			"allowRemux":true,"allowTranscode":true
		}
	}`)
	expectPlan(t, response, "VR viewport plan", []string{
		`"intent":"remux"`, `"viewMode":"viewport_2d"`, `"projection":"equirectangular_180"`,
		`"flatEyeMode":"left"`,
		`"stereoLayout":"side_by_side"`, `"sourceId":"source-near"`, `"preferred":"none"`,
		`"rendering":{"orientation":{"yaw":15,"pitch":-4,"roll":2}`, `"leftEyeRegion":{"u":0,"v":0,"width":0.5,"height":1}`,
		`"fallback":"software"`, `"reasonCodes":[`,
	}, []string{"/media/", "relativePath", "locator", "sha256"})
	if response.Header().Get("Velvet-API-Version") != "v1" {
		t.Fatalf("expected negotiated API version header, got %q", response.Header().Get("Velvet-API-Version"))
	}
	var result map[string]any
	if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
		t.Fatalf("decode playback plan: %v", err)
	}
}

func TestPlaybackPlanPublicSeamHonorsDecoderFrameCeilingWithoutFlatteningVR(t *testing.T) {
	tests := []struct {
		name                               string
		width, height, maxWidth, maxHeight int64
		allowTranscode                     bool
		status                             int
		intent                             string
	}{
		{"8K browser fallback", 8192, 4096, 4096, 2160, true, http.StatusOK, "transcode"},
		{"compatible 4K stays direct", 3840, 2160, 4096, 2160, true, http.StatusOK, "direct"},
		{"capable native client keeps 8K", 8192, 4096, 8192, 8192, true, http.StatusOK, "direct"},
		{"conversion unavailable", 8192, 4096, 4096, 2160, false, http.StatusConflict, ""},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			graph := playbackSceneGraphFixture()
			rendition := &graph.Editions[0].Presentations[1].Renditions[0].Rendition
			rendition.Container, rendition.Width, rendition.Height, rendition.Bitrate = "mp4", test.width, test.height, 55451355
			planner := playback.New(canonicalSceneStoreStub{graph: graph}, playbackCapabilityStub{})
			handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
				Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "fixture-user", Roles: []string{"user"}}},
				Scenes:   canonicalSceneStoreStub{graph: graph}, PlaybackPlanner: planner,
			})
			result := performJSONRequest(t, handler.Routes(), http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", map[string]any{
				"editionId": "edition-main", "presentationId": "presentation-vr", "renditionId": "rendition-vr",
				"capabilities": map[string]any{
					"containers": []string{"mp4"}, "videoCodecs": []string{"h264", "hevc"}, "audioCodecs": []string{"aac"},
					"maxWidth": test.maxWidth, "maxHeight": test.maxHeight, "maxBitrate": 200000000,
					"projections": []string{"equirectangular_180"}, "stereoLayouts": []string{"side_by_side"},
					"vrViewModes": []string{"viewport_2d"}, "preferredSourceIds": []string{}, "allowRemux": true, "allowTranscode": test.allowTranscode,
				},
			}, test.status)
			if test.status != http.StatusOK {
				return
			}
			if result["intent"] != test.intent {
				t.Fatalf("wrong delivery intent: %#v", result)
			}
			presentation := result["presentation"].(map[string]any)
			if presentation["projection"] != "equirectangular_180" || presentation["stereoLayout"] != "side_by_side" || presentation["viewMode"] != "viewport_2d" {
				t.Fatalf("VR was flattened: %#v", presentation)
			}
			streams := result["streamPlan"].(map[string]any)
			wantAction := "copy"
			if test.intent == "transcode" {
				wantAction = "transcode"
			}
			if streams["video"].(map[string]any)["action"] != wantAction {
				t.Fatalf("wrong video delivery: %#v", streams)
			}
			if streams["deliveredHdrFormat"] != "sdr" {
				t.Fatalf("wrong delivered HDR format: %#v", streams)
			}
		})
	}
}

func TestPlaybackPlanPublicSeamUsesDerived2DTranscodeWithSoftwareFallback(t *testing.T) {
	response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{capabilities: []generatedassets.Capability{
		{Key: "unhealthy", Backend: "qsv", Operation: "transcode", Packaged: true, Visible: true, Usable: true},
		{Key: "eligible", Backend: "nvidia", Operation: "transcode", Packaged: true, Visible: true,
			Usable: true, Healthy: true, Eligible: true, RuntimeSelector: "0"},
	}}, `{"presentationId":"presentation-vr","capabilities":{"containers":["mp4"],
		"videoCodecs":["h264"],"audioCodecs":["aac"],"maxWidth":1920,"maxHeight":1080,
		"maxBitrate":12000000,"projections":["rectilinear"],"stereoLayouts":["mono"],
		"vrViewModes":[],"preferredSourceIds":[],"allowRemux":true,"allowTranscode":true}}`)
	expectPlan(t, response, "derived-2D plan", []string{`"intent":"transcode"`, `"viewMode":"derived_2d"`,
		`"preferred":"nvidia"`, `"hardwareCapabilityKey":"eligible:live-hls:`}, []string{`"preferred":"qsv"`})
}

func TestPlaybackPlanPublicSeamDoesNotCollapseVRKindWithRectilinearProjection(t *testing.T) {
	graph := playbackSceneGraphFixture()
	graph.Editions[0].Presentations[1].Presentation.Projection = "rectilinear"
	response := planPlayback(t, graph, playbackCapabilityStub{}, `{"presentationId":"presentation-vr","capabilities":{"containers":["mkv"],
		"videoCodecs":["hevc"],"audioCodecs":["aac"],"maxWidth":4096,"maxHeight":4096,
		"maxBitrate":30000000,"projections":["rectilinear"],"stereoLayouts":["side_by_side"],
		"vrViewModes":["viewport_2d"],"preferredSourceIds":[],"allowRemux":false,"allowTranscode":false}}`)
	expectPlan(t, response, "VR presentation kind collapsed into flat playback", []string{`"viewMode":"viewport_2d"`},
		[]string{`"viewMode":"native"`})
}

func TestPlaybackPlanPublicSeamPrefersDirectFlatPlaybackAndFallsBackAcrossReplicas(t *testing.T) {
	graph := playbackSceneGraphFixture()
	for index := range graph.Editions[0].Presentations[0].Renditions {
		flatLocations := graph.Editions[0].Presentations[0].Renditions[index].Availability.AvailableLocations
		flatLocations[0].SourceKind = storage.LibrarySourceKindFilesystem
		flatLocations[1].Available = false
		graph.Editions[0].Presentations[0].Renditions[index].Availability.AvailableLocations = flatLocations
	}
	response := planPlayback(t, graph, playbackCapabilityStub{}, `{"capabilities":{"containers":["mp4"],"videoCodecs":["h264"],"audioCodecs":["aac"],
		"maxWidth":1920,"maxHeight":1080,"maxBitrate":10000000,"projections":["rectilinear"],
		"stereoLayouts":["mono"],"vrViewModes":[],"preferredSourceIds":["source-near"],
		"allowRemux":true,"allowTranscode":true}}`)
	expectPlan(t, response, "direct replica fallback", []string{`"intent":"direct"`, `"id":"presentation-flat"`,
		`"id":"rendition-flat"`, `"sourceId":"source-far"`, `"fallbacks":[`, `"sourceKind":"filesystem"`,
		`"executorPlan":{"preferred":"software"`}, []string{`"id":"presentation-vr"`})
}

func TestPlaybackPlanPublicSeamPrefersLocalReplicaWithoutExplicitPreference(t *testing.T) {
	response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{}, flatPlanRequest)
	expectPlan(t, response, "local replica plan", []string{`"sourceId":"source-near"`, `"local_replica_selected"`}, nil)
}

func TestPlaybackPlanPublicSeamKeepsDirectPlaybackWhenCapabilityProbeFails(t *testing.T) {
	response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{err: context.DeadlineExceeded}, flatPlanRequest)
	expectPlan(t, response, "direct playback should not depend on accelerator probing", []string{`"intent":"direct"`}, nil)
}

func TestPlaybackPlanPublicSeamRejectsUnsupportedVersionBeforePlanning(t *testing.T) {
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{})
	request := httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(`{}`))
	request.Header.Set("Velvet-API-Version", "v2")
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response, request)
	if response.Code != http.StatusUpgradeRequired || response.Header().Get("Velvet-API-Version") != "v1" {
		t.Fatalf("unexpected version response: %d %#v %s", response.Code, response.Header(), response.Body.String())
	}
}

func TestPlaybackPlanPublicSeamRejectsUnavailableOrInvalidRequestsSafely(t *testing.T) {
	for _, test := range []struct {
		name, body string
		status     int
		code       string
	}{
		{name: "invalid", body: `{}`, status: http.StatusBadRequest, code: "invalid_request"},
		{name: "unplayable", body: `{"presentationId":"presentation-vr","capabilities":{"containers":[],
			"videoCodecs":[],"audioCodecs":[],"maxWidth":1,"maxHeight":1,"maxBitrate":1,
			"projections":[],"stereoLayouts":[],"vrViewModes":[],"preferredSourceIds":[],
			"allowRemux":false,"allowTranscode":false}}`, status: http.StatusConflict, code: "no_playable_rendition"},
		{name: "remux without target container", body: `{"presentationId":"presentation-flat","capabilities":{"containers":[],
			"videoCodecs":["h264"],"audioCodecs":["aac"],"maxWidth":1920,"maxHeight":1080,"maxBitrate":10000000,
			"projections":["rectilinear"],"stereoLayouts":["mono"],"vrViewModes":[],"preferredSourceIds":[],
			"allowRemux":true,"allowTranscode":false}}`, status: http.StatusConflict, code: "no_playable_rendition"},
	} {
		t.Run(test.name, func(t *testing.T) {
			response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{}, test.body)
			if response.Code != test.status || !strings.Contains(response.Body.String(), test.code) ||
				strings.Contains(response.Body.String(), "/media/") {
				t.Fatalf("unexpected error response: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func playbackSceneGraphFixture() storage.CanonicalSceneGraph {
	now := time.Date(2026, time.August, 11, 20, 0, 0, 0, time.UTC)
	locations := []storage.AvailableLocation{
		{ID: "location-far", LibraryID: "library-1", SourceID: "source-far", SourceName: "Archive",
			SourceKind: storage.LibrarySourceKindNetwork, SourceEnabled: true, Available: true},
		{ID: "location-near", LibraryID: "library-1", SourceID: "source-near", SourceName: "Local SSD",
			SourceKind: storage.LibrarySourceKindFilesystem, SourceEnabled: true, Available: true},
	}
	flat := storage.PresentationGraph{
		Presentation: storage.Presentation{ID: "presentation-flat", EditionID: "edition-main", Kind: "flat",
			Projection: "rectilinear", StereoLayout: "mono", FlatViewMode: "native", CreatedAt: now},
		Renditions: []storage.RenditionGraph{{
			Rendition: storage.Rendition{ID: "rendition-flat-4k", Container: "mp4", VideoCodec: "h264",
				AudioCodec: "aac", Width: 3840, Height: 2160, Bitrate: 18_000_000},
			Availability: storage.BlobAvailability{BlobID: "blob-flat-4k", AvailableLocations: locations},
		}, {
			Rendition: storage.Rendition{ID: "rendition-flat", Container: "mp4", VideoCodec: "h264",
				AudioCodec: "aac", Width: 1920, Height: 1080, Bitrate: 8_000_000},
			Availability: storage.BlobAvailability{BlobID: "blob-flat", AvailableLocations: locations},
		}},
	}
	vr := storage.PresentationGraph{
		Presentation: storage.Presentation{ID: "presentation-vr", EditionID: "edition-main", Kind: "vr180",
			Projection: "equirectangular_180", StereoLayout: "side_by_side", EyeOrder: "left_first",
			FlatViewMode: "viewport", HorizontalFOV: 180, VerticalFOV: 180, CreatedAt: now,
			Rendering: storage.PresentationRenderingMetadata{
				Orientation:      storage.PresentationOrientation{Yaw: 15, Pitch: -4, Roll: 2},
				ProjectionBounds: storage.PresentationTextureRegion{Width: 1, Height: 1},
				LeftEyeRegion:    storage.PresentationTextureRegion{Width: .5, Height: 1},
				RightEyeRegion:   storage.PresentationTextureRegion{U: .5, Width: .5, Height: 1},
				LeftLens: storage.PresentationLensCalibration{Model: "none", Version: "1", FocalScale: 1, CenterX: .5, CenterY: .5,
					RadiusX: .5, RadiusY: .5, Coefficients: []float64{}},
				RightLens: storage.PresentationLensCalibration{Model: "none", Version: "1", FocalScale: 1, CenterX: .5, CenterY: .5,
					RadiusX: .5, RadiusY: .5, Coefficients: []float64{}},
			}},
		Renditions: []storage.RenditionGraph{{
			Rendition: storage.Rendition{ID: "rendition-vr", Container: "mkv", VideoCodec: "hevc",
				AudioCodec: "aac", Width: 3840, Height: 3840, Bitrate: 24_000_000},
			Availability: storage.BlobAvailability{BlobID: "blob-vr", AvailableLocations: locations},
		}},
	}
	return storage.CanonicalSceneGraph{
		Library: storage.Library{ID: "library-1", Name: "Main", CreatedAt: now, UpdatedAt: now},
		Scene:   storage.Scene{ID: "scene-1", LibraryID: "library-1", Title: "Feature", CreatedAt: now, UpdatedAt: now},
		Editions: []storage.EditionGraph{{
			Edition:       storage.Edition{ID: "edition-main", SceneID: "scene-1", Name: "Main", CreatedAt: now},
			Presentations: []storage.PresentationGraph{flat, vr},
		}},
	}
}

func TestPlaybackPlanAcceptsHEVCHDRCapabilityAndOmitsColorWarning(t *testing.T) {
	body := strings.Replace(flatPlanRequest, `"capabilities":{`, `"capabilities":{"hevcHdr":true,`, 1)
	response := planPlayback(t, playbackSceneGraphFixture(), playbackCapabilityStub{}, body)
	expectPlan(t, response, "hevcHdr request", []string{`"deliveredHdrFormat"`}, []string{`colorWarning`})
}

// colorWarningPlanner is a real planner whose plans warn that colors may look wrong.
type colorWarningPlanner struct{ httpapi.PlaybackPlanner }

func (planner colorWarningPlanner) Resolve(ctx context.Context, sceneID string, request playback.Request) (playback.Plan, error) {
	plan, err := planner.PlaybackPlanner.Resolve(ctx, sceneID, request)
	plan.Streams.ColorWarning = true
	return plan, err
}

func TestPlaybackPlanForwardsHEVCHDRAndSendsColorWarning(t *testing.T) {
	graph := playbackSceneGraphFixture()
	capture := &capturingPlanner{}
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fixture-user", Roles: []string{"user"}}},
		Scenes: canonicalSceneStoreStub{graph: graph}, PlaybackPlanner: capture,
	})
	body := strings.Replace(flatPlanRequest, `"capabilities":{`, `"capabilities":{"hevcHdr":true,`, 1)
	handler.Routes().ServeHTTP(httptest.NewRecorder(),
		httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body)))
	if len(capture.requests) != 1 || !capture.requests[0].Capabilities.HEVCHDR {
		t.Fatalf("requests = %+v", capture.requests)
	}

	handler = httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "fixture-user", Roles: []string{"user"}}},
		Scenes: canonicalSceneStoreStub{graph: graph},
		PlaybackPlanner: colorWarningPlanner{playback.New(canonicalSceneStoreStub{graph: graph},
			playbackCapabilityStub{})},
	})
	response := httptest.NewRecorder()
	handler.Routes().ServeHTTP(response,
		httptest.NewRequest(http.MethodPost, "/api/v1/scenes/scene-1/playback-plans", strings.NewReader(body)))
	expectPlan(t, response, "colorWarning plan", []string{`"colorWarning":true`}, nil)
}
