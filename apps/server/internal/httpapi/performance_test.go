package httpapi_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// headerPrincipalResolver maps the bearer value to a fixed test principal.
type headerPrincipalResolver map[string]httpapi.Principal

func (resolver headerPrincipalResolver) ResolveIdentity(request *http.Request) (httpapi.Principal, error) {
	token := strings.TrimPrefix(request.Header.Get("Authorization"), "Bearer ")
	principal, ok := resolver[token]
	if !ok {
		return httpapi.Principal{}, httpapi.ErrUnauthenticated
	}
	return principal, nil
}

var performancePrincipals = headerPrincipalResolver{
	"user":     {Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}},
	"user2":    {Kind: httpapi.PrincipalOIDCUser, Subject: "user-2", Roles: []string{"user"}},
	"admin":    {Kind: httpapi.PrincipalOIDCUser, Subject: "admin-1", Roles: []string{"admin"}},
	"device":   {Kind: httpapi.PrincipalDeviceToken, Subject: "tv", Scopes: []string{"catalog:read"}},
	"scanner":  {Kind: httpapi.PrincipalDeviceToken, Subject: "automation", Scopes: []string{"scan:trigger"}},
	"norole":   {Kind: httpapi.PrincipalOIDCUser, Subject: "nobody"},
	"issuer-a": {Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer-a.example", Subject: "shared-subject", Roles: []string{"user"}},
	"issuer-b": {Kind: httpapi.PrincipalOIDCUser, Issuer: "https://issuer-b.example", Subject: "shared-subject", Roles: []string{"user"}},
}

func newPerformanceHandler(t *testing.T, enabled bool, configure ...func(*httpapi.Dependencies)) (*httpapi.Handler, *storage.Database) {
	t.Helper()
	database, err := storage.Open(context.Background(), storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	deps := httpapi.Dependencies{
		Audit:                      database,
		Identity:                   performancePrincipals,
		PerformanceJourneys:        database,
		DisablePerformanceJourneys: !enabled,
	}
	for _, apply := range configure {
		apply(&deps)
	}
	return httpapi.NewTestHandler(t, deps), database
}

func performanceRequest(t *testing.T, routes http.Handler, method, target, token, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, target, strings.NewReader(body))
	if token != "" {
		request.Header.Set("Authorization", "Bearer "+token)
	}
	if body != "" {
		request.Header.Set("Content-Type", "application/json")
	}
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, request)
	return response
}

const validJourneyBody = `{"samples":[{"journey":"browse_page","platform":"web","build":"1.2.3+abc","durationMs":412.5,"serverMs":38}]}`

func TestRecordJourneyTimingsAuthorizesCatalogReaders(t *testing.T) {
	handler, _ := newPerformanceHandler(t, true)
	routes := handler.Routes()
	for token, want := range map[string]int{"user": http.StatusAccepted, "admin": http.StatusAccepted,
		"device": http.StatusAccepted, "scanner": http.StatusForbidden, "norole": http.StatusForbidden, "": http.StatusUnauthorized} {
		response := performanceRequest(t, routes, http.MethodPost, "/api/v1/performance/journey-timings", token, validJourneyBody)
		if response.Code != want {
			t.Fatalf("%q: status %d, want %d: %s", token, response.Code, want, response.Body.String())
		}
		if want == http.StatusAccepted && response.Body.Len() != 0 {
			t.Fatalf("%q: 202 must have an empty body, got %q", token, response.Body.String())
		}
	}
}

func TestRecordJourneyTimingsRejectsInvalidPayloads(t *testing.T) {
	handler, database := newPerformanceHandler(t, true)
	routes := handler.Routes()
	sample := func(fields string) string { return `{"samples":[{` + fields + `}]}` }
	base := `"journey":"scene_open","platform":"ios","build":"1.0"`
	tooMany := make([]string, 51)
	for index := range tooMany {
		tooMany[index] = `{` + base + `,"durationMs":1}`
	}
	cases := map[string]string{
		"empty object":         `{}`,
		"no samples":           `{"samples":[]}`,
		"too many samples":     `{"samples":[` + strings.Join(tooMany, ",") + `]}`,
		"unknown top field":    `{"samples":[{` + base + `,"durationMs":1}],"userId":"x"}`,
		"unknown sample field": sample(base + `,"durationMs":1,"sceneId":"abc"`),
		"case-folded field":    sample(base + `,"DurationMs":1`),
		"missing duration":     sample(base),
		"null duration":        sample(base + `,"durationMs":null`),
		"string duration":      sample(base + `,"durationMs":"1"`),
		"negative duration":    sample(base + `,"durationMs":-1`),
		"duration too large":   sample(base + `,"durationMs":600000.5`),
		"server too large":     sample(base + `,"durationMs":1,"serverMs":700000`),
		"unknown journey":      sample(`"journey":"checkout","platform":"ios","build":"1.0","durationMs":1`),
		"unknown platform":     sample(`"journey":"scene_open","platform":"windows","build":"1.0","durationMs":1`),
		"build bad characters": sample(`"journey":"scene_open","platform":"ios","build":"1.0/../x","durationMs":1`),
		"build too long":       sample(`"journey":"scene_open","platform":"ios","build":"` + strings.Repeat("a", 65) + `","durationMs":1`),
		"empty build":          sample(`"journey":"scene_open","platform":"ios","build":"","durationMs":1`),
		"trailing document":    validJourneyBody + `{}`,
		"not json":             `samples=1`,
		"samples not an array": `{"samples":{}}`,
		"oversized body":       `{"samples":[{` + base + `,"durationMs":1}],"pad":"` + strings.Repeat("x", 17<<10) + `"}`,
		"sample is not object": `{"samples":[1]}`,
		"journey not a string": sample(`"journey":1,"platform":"ios","build":"1.0","durationMs":1`),
	}
	for name, body := range cases {
		response := performanceRequest(t, routes, http.MethodPost, "/api/v1/performance/journey-timings", "admin", body)
		if response.Code != http.StatusBadRequest {
			t.Fatalf("%s: status %d, want 400: %s", name, response.Code, response.Body.String())
		}
	}
	summary, err := database.SummarizeJourneyTimings(context.Background(), timeLongAgo())
	if err != nil || len(summary) != 0 {
		t.Fatalf("invalid payloads stored samples: %#v %v", summary, err)
	}
}

// Keep the burst independent of database latency. The upload tests above
// exercise persistence against PostgreSQL.
type burstJourneyStore struct {
	httpapi.PerformanceJourneyStore
	writes int
}

func (store *burstJourneyStore) RecordJourneyTimingSamples(context.Context, []storage.JourneyTimingSample, time.Time) error {
	store.writes++
	return nil
}

func TestRecordJourneyTimingsRateLimitsPerPrincipal(t *testing.T) {
	checkJourneyBurst(t, "user", "user2")
}

func TestRecordJourneyTimingsRateLimitsSeparateIssuers(t *testing.T) {
	checkJourneyBurst(t, "issuer-a", "issuer-b")
}

func checkJourneyBurst(t *testing.T, first, other string) {
	t.Helper()
	synctest.Test(t, func(t *testing.T) {
		store := &burstJourneyStore{}
		routes := httpapi.NewTestHandler(t, httpapi.Dependencies{
			Identity: performancePrincipals, PerformanceJourneys: store,
		}).Routes()
		post := func(token string) *httptest.ResponseRecorder {
			return performanceRequest(t, routes, http.MethodPost, "/api/v1/performance/journey-timings", token, validJourneyBody)
		}
		for index := range 60 {
			if response := post(first); response.Code != http.StatusAccepted {
				t.Fatalf("request %d: %d %s", index+1, response.Code, response.Body.String())
			}
		}
		limited := post(first)
		if limited.Code != http.StatusTooManyRequests || !strings.Contains(limited.Body.String(), "performance_rate_limited") ||
			limited.Header().Get("Retry-After") == "" || store.writes != 60 {
			t.Fatalf("61st request: %d %v %s, writes=%d", limited.Code, limited.Header(), limited.Body.String(), store.writes)
		}
		if response := post(other); response.Code != http.StatusAccepted {
			t.Fatalf("separate principal was limited: %d", response.Code)
		}
		time.Sleep(time.Second)
		if post(first).Code != http.StatusAccepted || post(first).Code != http.StatusTooManyRequests || store.writes != 62 {
			t.Fatalf("expected exactly one replenished token, writes=%d", store.writes)
		}
	})
}

func TestJourneyTimingsDisabledReturnsNotFound(t *testing.T) {
	handler, _ := newPerformanceHandler(t, false)
	routes := handler.Routes()
	for _, request := range []struct{ method, target, body string }{
		{http.MethodPost, "/api/v1/performance/journey-timings", validJourneyBody},
		{http.MethodGet, "/api/v1/performance/journey-timings/summary", ""},
	} {
		response := performanceRequest(t, routes, request.method, request.target, "admin", request.body)
		if response.Code != http.StatusNotFound || !strings.Contains(response.Body.String(), "performance_journeys_disabled") {
			t.Fatalf("%s %s: %d %s", request.method, request.target, response.Code, response.Body.String())
		}
	}
}

func TestJourneyTimingSummaryIsAdministrativeAndAggregated(t *testing.T) {
	handler, _ := newPerformanceHandler(t, true)
	routes := handler.Routes()
	samples := make([]string, 0, 10)
	for value := 1; value <= 10; value++ {
		samples = append(samples, fmt.Sprintf(`{"journey":"search_results","platform":"android","build":"9","durationMs":%d,"serverMs":%d}`, value*10, value))
	}
	samples = append(samples, `{"journey":"app_ready","platform":"web","build":"9","durationMs":5}`)
	if response := performanceRequest(t, routes, http.MethodPost, "/api/v1/performance/journey-timings", "device",
		`{"samples":[`+strings.Join(samples, ",")+`]}`); response.Code != http.StatusAccepted {
		t.Fatalf("seed: %d %s", response.Code, response.Body.String())
	}
	for _, token := range []string{"user", "device"} {
		if response := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/journey-timings/summary", token, ""); response.Code != http.StatusForbidden {
			t.Fatalf("%s read the summary: %d", token, response.Code)
		}
	}
	if response := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/journey-timings/summary?window=1y", "admin", ""); response.Code != http.StatusBadRequest {
		t.Fatalf("invalid window: %d", response.Code)
	}
	response := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/journey-timings/summary?window=7d", "admin", "")
	if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "private, no-store" {
		t.Fatalf("summary: %d %v %s", response.Code, response.Header(), response.Body.String())
	}
	var body struct {
		Window      string                       `json:"window"`
		GeneratedAt string                       `json:"generatedAt"`
		Journeys    []map[string]json.RawMessage `json:"journeys"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Window != "7d" || body.GeneratedAt == "" || len(body.Journeys) != 2 {
		t.Fatalf("summary body: %s", response.Body.String())
	}
	small, large := body.Journeys[0], body.Journeys[1]
	if string(small["journey"]) != `"app_ready"` || string(small["count"]) != "1" || string(small["p50Ms"]) != "null" ||
		string(small["p95Ms"]) != "null" || small["serverP75Ms"] != nil {
		t.Fatalf("small group: %s", response.Body.String())
	}
	if string(large["journey"]) != `"search_results"` || string(large["platform"]) != `"android"` || string(large["count"]) != "10" ||
		string(large["p50Ms"]) != "50" || string(large["p75Ms"]) != "80" || string(large["p95Ms"]) != "100" || string(large["serverP75Ms"]) != "8" {
		t.Fatalf("large group: %s", response.Body.String())
	}
	for _, group := range body.Journeys {
		if len(group) > 7 {
			t.Fatalf("summary group exposes unexpected fields: %v", group)
		}
	}
	defaulted := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/journey-timings/summary", "admin", "")
	if defaulted.Code != http.StatusOK || !strings.Contains(defaulted.Body.String(), `"window":"24h"`) {
		t.Fatalf("default window: %d %s", defaulted.Code, defaulted.Body.String())
	}
}

func TestPlaybackStartupSummaryIsAdministrative(t *testing.T) {
	tracker := playback.NewStartupTracker()
	handler, _ := newPerformanceHandler(t, true, func(deps *httpapi.Dependencies) { deps.PlaybackStartup = tracker })
	for index := range 6 {
		id := fmt.Sprintf("session-%d", index)
		tracker.SessionCreated(id)
		tracker.PipelineStarted(id, "copy")
		tracker.FirstSegmentPublished(id)
		tracker.FirstSegmentServed(id)
	}
	routes := handler.Routes()
	for token, want := range map[string]int{"user": http.StatusForbidden, "device": http.StatusForbidden, "": http.StatusUnauthorized} {
		if response := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/playback-startup", token, ""); response.Code != want {
			t.Fatalf("%q: %d, want %d", token, response.Code, want)
		}
	}
	response := performanceRequest(t, routes, http.MethodGet, "/api/v1/performance/playback-startup", "admin", "")
	if response.Code != http.StatusOK {
		t.Fatalf("admin: %d %s", response.Code, response.Body.String())
	}
	var body struct {
		Capacity    int `json:"capacity"`
		SampleCount int `json:"sampleCount"`
		Stages      []struct {
			Stage string   `json:"stage"`
			Count int      `json:"count"`
			P50MS *float64 `json:"p50Ms"`
		} `json:"stages"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body.Capacity != 200 || body.SampleCount != 6 || len(body.Stages) != 4 || body.Stages[3].Stage != "session_to_first_served" ||
		body.Stages[0].P50MS == nil || strings.Contains(response.Body.String(), "session-") {
		t.Fatalf("startup summary: %s", response.Body.String())
	}
}

func TestPProfIsAdministrativeAndOffByDefault(t *testing.T) {
	handler, _ := newPerformanceHandler(t, true)
	if response := performanceRequest(t, handler.Routes(), http.MethodGet, "/api/v1/admin/debug/pprof/", "admin", ""); response.Code != http.StatusNotFound {
		t.Fatalf("pprof reachable while off: %d", response.Code)
	}
	handler, _ = newPerformanceHandler(t, true, func(deps *httpapi.Dependencies) { deps.PProf = true })
	routes := handler.Routes()
	for _, target := range []string{"/api/v1/admin/debug/pprof/", "/api/v1/admin/debug/pprof/heap?debug=1",
		"/api/v1/admin/debug/pprof/goroutine?debug=1", "/api/v1/admin/debug/pprof/symbol"} {
		for token, want := range map[string]int{"": http.StatusUnauthorized, "user": http.StatusForbidden,
			"device": http.StatusForbidden, "scanner": http.StatusForbidden} {
			if response := performanceRequest(t, routes, http.MethodGet, target, token, ""); response.Code != want {
				t.Fatalf("%s as %q: %d, want %d", target, token, response.Code, want)
			}
		}
		response := performanceRequest(t, routes, http.MethodGet, target, "admin", "")
		if response.Code != http.StatusOK || response.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s as admin: %d %v", target, response.Code, response.Header())
		}
	}
	if response := performanceRequest(t, routes, http.MethodGet, "/api/v1/admin/debug/pprof/cmdline", "admin", ""); response.Code == http.StatusOK {
		t.Fatal("pprof cmdline must not be exposed")
	}
}

func timeLongAgo() time.Time { return time.Now().Add(-365 * 24 * time.Hour) }

func TestServingFirstPlaybackSegmentCompletesStartupTimeline(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "playback", "session-1"), 0o750); err != nil {
		t.Fatal(err)
	}
	for name, body := range map[string]string{"master.m3u8": "#EXTM3U\n", "segment.m4s": "0123456789"} {
		if err := os.WriteFile(filepath.Join(root, "playback", "session-1", name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	principal := httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "user-1", Roles: []string{"user"}}
	store := &playbackSessionStoreStub{session: storage.PlaybackSession{ID: "session-1", Status: "running",
		OwnerSubjectDigest: httpapi.PrincipalIdentityDigest(principal)},
		resources: []storage.PlaybackResource{
			{ID: "master-1", SessionID: "session-1", Kind: "master", StorageKey: "playback/session-1/master.m3u8",
				ContentType: "application/vnd.apple.mpegurl", SizeBytes: 8, ChecksumSHA256: strings.Repeat("a", 64)},
			{ID: "segment-1", SessionID: "session-1", Kind: "segment", StorageKey: "playback/session-1/segment.m4s",
				ContentType: "video/iso.segment", SizeBytes: 10, ChecksumSHA256: strings.Repeat("b", 64)},
		}}
	tracker := playback.NewStartupTracker()
	tracker.SessionCreated("session-1")
	tracker.PipelineStarted("session-1", "copy")
	tracker.FirstSegmentPublished("session-1")
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		GeneratedAssetRoot: root,
		PlaybackSessions:   store,
		PlaybackStartup:    tracker,
		Identity:           identityResolverStub{principal: principal},
	})
	routes := handler.Routes()
	for _, request := range []struct{ method, target string }{
		{http.MethodGet, "/api/v1/playback-sessions/session-1/master.m3u8"},
		{http.MethodHead, "/api/v1/playback-sessions/session-1/resources/segment-1"},
	} {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequest(request.method, request.target, nil))
		if response.Code != http.StatusOK {
			t.Fatalf("%s %s: %d %s", request.method, request.target, response.Code, response.Body.String())
		}
		if tracker.Summary().SampleCount != 0 {
			t.Fatalf("%s %s completed the startup timeline", request.method, request.target)
		}
	}
	for range 2 {
		response := httptest.NewRecorder()
		routes.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/api/v1/playback-sessions/session-1/resources/segment-1", nil))
		if response.Code != http.StatusOK {
			t.Fatalf("segment: %d %s", response.Code, response.Body.String())
		}
	}
	if count := tracker.Summary().SampleCount; count != 1 {
		t.Fatalf("startup samples = %d, want exactly one per session", count)
	}
}
