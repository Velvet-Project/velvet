package application

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/assetstore"
	"github.com/Velvet-Project/velvet-server/internal/catalogread"
	"github.com/Velvet-Project/velvet-server/internal/config"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/filelifecycle"
	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/userdata"
)

func TestPluginEnabledAtRuntimeHandsOffAndServesRows(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	database, dsn, library, scene := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	routes := handoffRoutes(t, database, handoff, configuration.OIDCIssuer)
	body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
		t.Fatalf("rows must stay unavailable before the plugin is enabled: %#v", body)
	}

	provider.setEnabled(true)
	handoff.Trigger(ctx)

	body = performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusOK)
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("handed-off continue page: %#v", body)
	}
	item := items[0].(map[string]any)
	if item["positionMs"] != float64(10000) || item["scene"].(map[string]any)["id"] != scene.ID {
		t.Fatalf("continue did not return the legacy resume: %#v", item)
	}
	assertResumeTable(t, ctx, dsn, false)
	if library.ID == "" {
		t.Fatal("library was not created")
	}
}

func TestUserDataHandoffFailureRetriesOnLaterTrigger(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	database, dsn, _, scene := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	current := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	handoff.now = func() time.Time { return current }
	// This test drives the explicit trigger. The automatic timer is covered
	// separately and must not fire underneath these calls.
	handoff.after = func(time.Duration) (<-chan time.Time, func()) {
		return make(chan time.Time), func() {}
	}
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	routes := handoffRoutes(t, database, handoff, configuration.OIDCIssuer)
	provider.setEnabled(true)
	provider.fail = true
	handoff.Trigger(ctx)

	assertResumeTable(t, ctx, dsn, true)
	body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
		t.Fatalf("failed handoff must keep user data unavailable: %#v", body)
	}
	if provider.importAttempts() != 1 {
		t.Fatalf("failed handoff attempts = %d, want 1", provider.importAttempts())
	}

	handoff.Trigger(ctx)
	assertResumeTable(t, ctx, dsn, true)
	if provider.importAttempts() != 1 {
		t.Fatalf("retry inside the backoff called the plugin again: attempts=%d", provider.importAttempts())
	}

	current = current.Add(time.Second)
	provider.fail = false
	handoff.Trigger(ctx)
	assertResumeTable(t, ctx, dsn, false)
	body = performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusOK)
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("retried continue page: %#v", body)
	}
	item := items[0].(map[string]any)
	if item["positionMs"] != float64(10000) || item["scene"].(map[string]any)["id"] != scene.ID {
		t.Fatalf("retried continue did not return the legacy resume: %#v", item)
	}
	if provider.importAttempts() != 2 || provider.importCount() != 1 {
		t.Fatalf("retry imports: attempts=%d stored=%d", provider.importAttempts(), provider.importCount())
	}
}

func TestUserDataStaysUnavailableWhileHandoffIsPending(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	database, dsn, _, scene := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	routes := handoffRoutes(t, database, handoff, configuration.OIDCIssuer)
	provider.setEnabled(true)

	body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
		t.Fatalf("enabled plugin must stay unavailable until the handoff runs: %#v", body)
	}
	assertResumeTable(t, ctx, dsn, true)

	started, release := provider.prepareBlock()
	done := make(chan struct{})
	go func() {
		handoff.Trigger(ctx)
		close(done)
	}()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handoff did not reach the plugin")
	}
	body = performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
		t.Fatalf("running handoff must stay unavailable: %#v", body)
	}
	release()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("handoff did not finish")
	}

	body = performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusOK)
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("continue after the handoff: %#v", body)
	}
	item := items[0].(map[string]any)
	if item["positionMs"] != float64(10000) || item["scene"].(map[string]any)["id"] != scene.ID {
		t.Fatalf("continue after the handoff did not return the legacy resume: %#v", item)
	}
	assertResumeTable(t, ctx, dsn, false)
}

func TestPendingUserDataRequestsDoNotScaleWithLegacyRows(t *testing.T) {
	ctx := context.Background()
	provider := &memoryUserData{}
	database, dsn, library, scene := openDatabaseWithLegacyResume(t, ctx, config.Config{}, provider)
	handoff := newUserDataHandoff(database, provider)
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	waitParked(t, handoff, 0, false)
	routes := handoffRoutes(t, database, handoff, "https://issuer.example")
	raw := openRaw(t, dsn)
	defer raw.Close()
	// Exercise all four recognized legacy tables with real rows. Fixture writes
	// and the startup inspection stay outside the measured request calls.
	for _, statement := range []string{
		`INSERT INTO home_rail_favorites SELECT subject, library_id, scene_id, updated_at FROM home_rail_resume`,
		`CREATE TABLE scene_resume AS SELECT * FROM home_rail_resume`,
		`CREATE TABLE scene_favorites AS SELECT * FROM home_rail_favorites`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	requests := []struct {
		name string
		call func(*testing.T)
	}{
		{"system-info", func(t *testing.T) {
			body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/system/info", http.StatusOK)
			if body["userData"].(map[string]any)["available"] != false {
				t.Fatal("pending user data advertised as available")
			}
		}},
		{"continue", func(t *testing.T) {
			body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
			if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
				t.Fatalf("wrong rail denial: %#v", body)
			}
		}},
		{"invoke", func(t *testing.T) {
			_, err := handoff.Invoke(ctx, "dummy-subject", "user", userdata.Request{
				Operation: userdata.OpListContinue,
			})
			if err != userdata.ErrUnavailable {
				t.Fatalf("pending invocation: %v", err)
			}
		}},
	}
	small := make([]float64, len(requests))
	for i, request := range requests {
		small[i] = testing.AllocsPerRun(5, func() { request.call(t) })
	}
	if _, err := raw.ExecContext(ctx, `WITH RECURSIVE dummy(n) AS (
		VALUES(1) UNION ALL SELECT n + 1 FROM dummy WHERE n < 1999
	) INSERT INTO home_rail_resume SELECT 'dummy-' || n, $1, $2, 10000, 60000,
		'2026-10-01T00:00:00Z' FROM dummy`, library.ID, scene.ID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`DELETE FROM home_rail_favorites`,
		`INSERT INTO home_rail_favorites SELECT subject, library_id, scene_id, updated_at FROM home_rail_resume`,
		`DELETE FROM scene_resume`,
		`INSERT INTO scene_resume SELECT * FROM home_rail_resume`,
		`DELETE FROM scene_favorites`,
		`INSERT INTO scene_favorites SELECT * FROM home_rail_favorites`,
	} {
		if _, err := raw.ExecContext(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	for i, request := range requests {
		t.Run(request.name, func(t *testing.T) {
			large := testing.AllocsPerRun(5, func() { request.call(t) })
			t.Logf("allocations/request with 1 versus 2000 rows/table: %.0f versus %.0f", small[i], large)
			// Compare growth, not a Go/driver-specific byte ceiling or timing.
			// A 2000x row increase must not even double per-request allocations.
			if large > 2*small[i] {
				t.Fatalf("request work scales with retained legacy rows: %.0f -> %.0f allocations", small[i], large)
			}
		})
	}
}

func TestUserDataRequestsDetectExternalLegacyCleanup(t *testing.T) {
	for _, cleanup := range []string{"DELETE FROM home_rail_resume", "DROP TABLE home_rail_resume"} {
		t.Run(cleanup, func(t *testing.T) {
			ctx := context.Background()
			provider := &memoryUserData{permanent: true}
			provider.setEnabled(true)
			database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, config.Config{OIDCIssuer: "https://issuer.example"}, provider)
			handoff := newUserDataHandoff(database, provider)
			t.Cleanup(handoff.Close)
			if err := handoff.start(ctx); err != nil {
				t.Fatal(err)
			}
			waitParked(t, handoff, 0, false)
			if provider.importAttempts() != 1 {
				t.Fatal("fixture did not reach the permanent export failure")
			}
			routes := handoffRoutes(t, database, handoff, "https://issuer.example")
			performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
			raw := openRaw(t, dsn)
			defer raw.Close()
			if _, err := raw.ExecContext(ctx, cleanup); err != nil {
				t.Fatal(err)
			}
			body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/system/info", http.StatusOK)
			if body["userData"].(map[string]any)["available"] != true {
				t.Fatalf("external cleanup was not observed: %#v", body["userData"])
			}
			performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusOK)
			if _, err := handoff.Invoke(ctx, "dummy-subject", "user", userdata.Request{
				Operation: userdata.OpListContinue,
			}); err != nil {
				t.Fatalf("invocation after external cleanup: %v", err)
			}
			if provider.importAttempts() != 1 {
				t.Fatal("request retried reconciliation after a permanent failure")
			}
		})
	}
}

func TestMultipleOIDCIssuersStartWithoutHandoff(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{
		OIDCIssuer:            "https://issuer.example",
		OIDCAdditionalClients: []config.OIDCClient{{Issuer: "https://other.example", ClientID: "other"}},
	}
	provider := &memoryUserData{}
	provider.setEnabled(true)
	database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	current := time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC)
	handoff.now = func() time.Time { return current }
	t.Cleanup(handoff.Close)
	previous := slog.Default()
	var logs bytes.Buffer
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })

	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	routes := handoffRoutes(t, database, handoff, configuration.OIDCIssuer)
	assertResumeTable(t, ctx, dsn, true)
	body := performHandoffRequest(t, routes, http.MethodGet, "/api/v1/continue", http.StatusServiceUnavailable)
	if body["error"].(map[string]any)["code"] != "user_data_unavailable" {
		t.Fatalf("ambiguous issuers must keep user data unavailable: %#v", body)
	}
	if provider.importAttempts() != 0 {
		t.Fatalf("ambiguous issuers exported %d times", provider.importAttempts())
	}
	if !strings.Contains(logs.String(), "single OIDC issuer") {
		t.Fatalf("startup log did not explain the skipped handoff:\n%s", logs.String())
	}

	current = current.Add(time.Second)
	handoff.Trigger(ctx)
	assertResumeTable(t, ctx, dsn, true)
	if provider.importAttempts() != 0 {
		t.Fatalf("retry exported ambiguous rows %d times", provider.importAttempts())
	}
}

func TestUserDataHandoffRetriesAfterBackoffWithoutAnotherTrigger(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	provider.setEnabled(true)
	provider.fail = true
	database, dsn, _, scene := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	clock := newHandoffClock(time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC))
	handoff.now = clock.Now
	handoff.after = clock.After
	t.Cleanup(handoff.Close)

	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	if provider.importAttempts() != 1 {
		t.Fatalf("first attempt = %d, want 1", provider.importAttempts())
	}
	parked := waitParked(t, handoff, 0, true)
	provider.fail = false
	clock.Advance(time.Second)

	// The plugin acknowledges the import before the handoff transaction drops
	// the legacy table, so wait for the scheduler to finish the attempt.
	waitParked(t, handoff, parked, false)
	assertResumeTable(t, ctx, dsn, false)
	body := performHandoffRequest(t, handoffRoutes(t, database, handoff, configuration.OIDCIssuer), http.MethodGet, "/api/v1/continue", http.StatusOK)
	items := body["items"].([]any)
	if len(items) != 1 {
		t.Fatalf("automatic retry continue page: %#v", body)
	}
	item := items[0].(map[string]any)
	if item["positionMs"] != float64(10000) || item["scene"].(map[string]any)["id"] != scene.ID {
		t.Fatalf("automatic retry did not return the legacy resume: %#v", item)
	}
	if provider.importAttempts() != 2 || provider.importCount() != 1 {
		t.Fatalf("automatic retry imports: attempts=%d stored=%d", provider.importAttempts(), provider.importCount())
	}
}

func TestPermanentUserDataHandoffDoesNotRetryOnTimer(t *testing.T) {
	t.Run("multiple issuers", func(t *testing.T) {
		ctx := context.Background()
		configuration := config.Config{
			OIDCIssuer:            "https://issuer.example",
			OIDCAdditionalClients: []config.OIDCClient{{Issuer: "https://other.example", ClientID: "other"}},
		}
		provider := &memoryUserData{}
		provider.setEnabled(true)
		database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
		handoff, clock, logs := permanentHandoff(t, database, provider)
		if err := handoff.start(ctx); err != nil {
			t.Fatal(err)
		}
		assertPermanentStop(t, clock, logs)
		clock.Advance(time.Minute)
		if provider.importAttempts() != 0 {
			t.Fatalf("timer retried an ambiguous issuer handoff %d times", provider.importAttempts())
		}
		handoff.Trigger(ctx)
		assertResumeTable(t, ctx, dsn, true)
		if count := strings.Count(logs.String(), "user-data handoff stopped"); count != 1 {
			t.Fatalf("permanent handoff log count=%d, want one\n%s", count, logs.String())
		}
	})

	t.Run("plugin rejects capacity", func(t *testing.T) {
		ctx := context.Background()
		configuration := config.Config{OIDCIssuer: "https://issuer.example"}
		provider := &memoryUserData{}
		provider.setEnabled(true)
		provider.permanent = true
		database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
		handoff, clock, logs := permanentHandoff(t, database, provider)
		if err := handoff.start(ctx); err != nil {
			t.Fatal(err)
		}
		if provider.importAttempts() != 1 {
			t.Fatalf("rejected import attempts = %d, want 1", provider.importAttempts())
		}
		assertPermanentStop(t, clock, logs)
		clock.Advance(time.Minute)
		clock.Advance(time.Minute)
		if provider.importAttempts() != 1 {
			t.Fatalf("timer retried a rejected import: attempts=%d", provider.importAttempts())
		}
		handoff.Trigger(ctx)
		assertResumeTable(t, ctx, dsn, true)
		if provider.importAttempts() != 2 {
			t.Fatalf("explicit trigger after a permanent failure attempts=%d, want 2", provider.importAttempts())
		}
		if clock.Armed() {
			t.Fatal("explicit permanent failure armed another timer")
		}
		if count := strings.Count(logs.String(), "user-data handoff stopped"); count != 1 {
			t.Fatalf("permanent handoff log count=%d, want one\n%s", count, logs.String())
		}
		if !strings.Contains(logs.String(), "resume import limit reached") {
			t.Fatalf("permanent log did not include the plugin rejection:\n%s", logs.String())
		}
	})
}

func TestUserDataHandoffStopsRetryingWhenThePluginIsUnusable(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	provider.setEnabled(true)
	provider.fail = true
	database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	clock := newHandoffClock(time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC))
	handoff.now = clock.Now
	handoff.after = clock.After
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	parked := waitParked(t, handoff, 0, true)
	provider.setEnabled(false)
	clock.Advance(time.Second)
	settled := waitParked(t, handoff, parked, false)
	if provider.importAttempts() != 1 {
		t.Fatalf("unusable retry imported again: attempts=%d", provider.importAttempts())
	}
	clock.Advance(time.Minute)
	clock.Advance(time.Minute)
	if provider.importAttempts() != 1 || clock.Armed() {
		t.Fatalf("unusable plugin kept a retry armed: attempts=%d armed=%v", provider.importAttempts(), clock.Armed())
	}
	assertResumeTable(t, ctx, dsn, true)

	provider.setEnabled(true)
	provider.fail = false
	handoff.Signal()
	// The plugin acknowledges the import before the handoff transaction drops
	// the legacy table, so wait for the scheduler to finish the attempt.
	waitParked(t, handoff, settled, false)
	if provider.importCount() != 1 {
		t.Fatalf("enable did not restart the handoff: imports=%d", provider.importCount())
	}
	assertResumeTable(t, ctx, dsn, false)
}

func TestEnableReturnsBeforeUserDataHandoffAndCancelDoesNotAbortIt(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	database, dsn, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	t.Cleanup(handoff.Close)
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}

	registry := registryWithDisabledUserData(t)
	provider.setEnabled(true)
	started, unblock := provider.prepareBlock()
	t.Cleanup(unblock)
	registry.SetUserDataReadyHook(func() { handoff.Signal() })

	enableCtx, cancel := context.WithCancel(context.Background())
	defer cancel()
	returned := make(chan error, 1)
	go func() {
		_, err := registry.Enable(enableCtx, extensions.UserDataPluginID)
		returned <- err
	}()
	select {
	case err := <-returned:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("Enable blocked until the user-data import finished")
	}
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("handoff did not reach the plugin")
	}
	cancel()
	if err := provider.contextErr(); err != nil {
		t.Fatal("canceling Enable aborted the handoff")
	}
	unblock()
	waitFor(t, "handoff to commit after Enable was canceled", func() bool {
		raw := openRaw(t, dsn)
		defer raw.Close()
		var tables int
		if err := raw.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = 'home_rail_resume'`).Scan(&tables); err != nil {
			return false
		}
		return tables == 0
	})
}

func TestUserDataHandoffShutdownStopsScheduler(t *testing.T) {
	ctx := context.Background()
	configuration := config.Config{OIDCIssuer: "https://issuer.example"}
	provider := &memoryUserData{}
	provider.setEnabled(true)
	provider.fail = true
	database, _, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, provider)
	handoff := newUserDataHandoff(database, provider)
	clock := newHandoffClock(time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC))
	handoff.now = clock.Now
	handoff.after = clock.After
	if err := handoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	clock.WaitArmed(t)
	if handoffSchedulerGoroutines() < 1 {
		t.Fatal("retry scheduler was not running")
	}
	handoff.Close()
	waitHandoffSchedulerGone(t)
	attempts := provider.importAttempts()
	clock.Advance(time.Minute)
	if provider.importAttempts() != attempts {
		t.Fatalf("shutdown did not stop the retry: attempts %d -> %d", attempts, provider.importAttempts())
	}

	blocked := &memoryUserData{}
	blockedDatabase, _, _, _ := openDatabaseWithLegacyResume(t, ctx, configuration, blocked)
	blockedHandoff := newUserDataHandoff(blockedDatabase, blocked)
	if err := blockedHandoff.start(ctx); err != nil {
		t.Fatal(err)
	}
	blocked.setEnabled(true)
	started, unblock := blocked.prepareBlock()
	t.Cleanup(unblock)
	t.Cleanup(blockedHandoff.Close)
	blockedHandoff.Signal()
	select {
	case <-started:
	case <-time.After(5 * time.Second):
		t.Fatal("in-flight handoff did not reach the plugin")
	}
	done := make(chan struct{})
	go func() {
		blockedHandoff.Close()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("shutdown waited on the in-flight handoff")
	}
	if blocked.contextErr() == nil {
		t.Fatal("shutdown left the in-flight handoff running")
	}
	waitHandoffSchedulerGone(t)
}

func permanentHandoff(t *testing.T, database *storage.Database, provider *memoryUserData) (*userDataHandoff, *handoffClock, *bytes.Buffer) {
	t.Helper()
	handoff := newUserDataHandoff(database, provider)
	clock := newHandoffClock(time.Date(2026, 10, 6, 12, 0, 0, 0, time.UTC))
	handoff.now = clock.Now
	handoff.after = clock.After
	t.Cleanup(handoff.Close)
	previous := slog.Default()
	logs := &bytes.Buffer{}
	slog.SetDefault(slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return handoff, clock, logs
}

func assertPermanentStop(t *testing.T, clock *handoffClock, logs *bytes.Buffer) {
	t.Helper()
	if clock.Armed() {
		t.Fatal("permanent failure armed a retry timer")
	}
	if count := strings.Count(logs.String(), "user-data handoff stopped"); count != 1 {
		t.Fatalf("permanent handoff log count=%d, want one\n%s", count, logs.String())
	}
	if strings.Count(logs.String(), "user-data handoff failed") != 0 {
		t.Fatalf("permanent failure was logged as a retryable failure:\n%s", logs.String())
	}
	clock.Advance(time.Minute)
	if clock.Armed() {
		t.Fatal("advancing time armed a retry after a permanent failure")
	}
}

func waitParked(t *testing.T, handoff *userDataHandoff, after int, timer bool) int {
	t.Helper()
	done := make(chan int, 1)
	go func() {
		handoff.mu.Lock()
		defer handoff.mu.Unlock()
		for handoff.parkedGen <= after || handoff.timerArmed != timer {
			handoff.parked.Wait()
		}
		done <- handoff.parkedGen
	}()
	select {
	case generation := <-done:
		return generation
	case <-time.After(2 * time.Second):
		t.Fatalf("scheduler did not park (timer=%v after generation %d)", timer, after)
		return 0
	}
}

func waitFor(t *testing.T, what string, ready func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if ready() {
			return
		}
		runtime.Gosched()
	}
	t.Fatalf("timed out waiting for %s", what)
}

func handoffSchedulerGoroutines() int {
	buffer := make([]byte, 1<<20)
	count := runtime.Stack(buffer, true)
	return strings.Count(string(buffer[:count]), "(*userDataHandoff).loop")
}

func waitHandoffSchedulerGone(t *testing.T) {
	t.Helper()
	deadline := time.Now().Add(time.Second)
	for handoffSchedulerGoroutines() != 0 {
		if time.Now().After(deadline) {
			t.Fatal("shutdown left the retry scheduler running")
		}
		runtime.Gosched()
	}
}

type handoffClock struct {
	mu     sync.Mutex
	now    time.Time
	timers []*handoffTimer
	armed  chan struct{}
}

type handoffTimer struct {
	when time.Time
	ch   chan time.Time
	stop bool
}

func newHandoffClock(now time.Time) *handoffClock {
	return &handoffClock{now: now, armed: make(chan struct{}, 8)}
}

func (clock *handoffClock) Now() time.Time {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	return clock.now
}

func (clock *handoffClock) After(delay time.Duration) (<-chan time.Time, func()) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	timer := &handoffTimer{when: clock.now.Add(delay), ch: make(chan time.Time, 1)}
	if delay <= 0 {
		timer.ch <- clock.now
		timer.stop = true
	} else {
		clock.timers = append(clock.timers, timer)
		select {
		case clock.armed <- struct{}{}:
		default:
		}
	}
	return timer.ch, func() {
		clock.mu.Lock()
		timer.stop = true
		clock.mu.Unlock()
	}
}

func (clock *handoffClock) Advance(delay time.Duration) {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	clock.now = clock.now.Add(delay)
	for _, timer := range clock.timers {
		if timer.stop || timer.when.After(clock.now) {
			continue
		}
		timer.stop = true
		select {
		case timer.ch <- clock.now:
		default:
		}
	}
}

func (clock *handoffClock) Armed() bool {
	clock.mu.Lock()
	defer clock.mu.Unlock()
	for _, timer := range clock.timers {
		if !timer.stop {
			return true
		}
	}
	return false
}

func (clock *handoffClock) WaitArmed(t *testing.T) {
	t.Helper()
	if clock.Armed() {
		return
	}
	select {
	case <-clock.armed:
	case <-time.After(2 * time.Second):
		t.Fatal("handoff did not schedule a retry")
	}
}

func registryWithDisabledUserData(t *testing.T) *extensions.Registry {
	t.Helper()
	registry, err := extensions.NewRegistry(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = registry.Close() })
	manifest := extensions.Manifest{
		ID: extensions.UserDataPluginID, Name: "Fake user data", Version: "1.0.0",
		ContractRange: extensions.ContractVersion, Executable: "home-rails-fake.wasm",
		Permissions: []extensions.Permission{extensions.PermissionUserData},
		Resources:   []string{extensions.UserDataResource},
		Limits:      extensions.Limits{TimeoutSeconds: 10, MaxConcurrentTasks: 1, MaxStorageBytes: 1 << 20, MaxResponseBytes: 1 << 20},
	}
	digest := hex.EncodeToString(make([]byte, 32))
	wasm := buildHomeRailsWASM(t)
	if _, err := registry.Install(context.Background(), extensions.BundledOrigin(), manifest, wasm, digest); err != nil {
		t.Fatal(err)
	}
	if _, _, err := registry.Activate(context.Background(), manifest.ID, digest, []extensions.Permission{extensions.PermissionUserData}); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.CompleteActivation(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Disable(context.Background(), manifest.ID); err != nil {
		t.Fatal(err)
	}
	return registry
}

func buildHomeRailsWASM(t *testing.T) []byte {
	t.Helper()
	output := filepath.Join(t.TempDir(), "home-rails-fake.wasm")
	command := exec.Command("go", "build", "-o", output, "../../examples/extensions/home-rails-fake")
	command.Env = append(os.Environ(), "GOOS=wasip1", "GOARCH=wasm")
	if result, err := command.CombinedOutput(); err != nil {
		t.Fatalf("build user-data fixture: %v: %s", err, result)
	}
	payload, err := os.ReadFile(output)
	if err != nil {
		t.Fatal(err)
	}
	return payload
}

type handoffPrincipal struct{}

func (handoffPrincipal) ResolveIdentity(*http.Request) (httpapi.Principal, error) {
	return httpapi.Principal{Kind: httpapi.PrincipalOIDCUser, Subject: "alice",
		Issuer: "https://issuer.example", Roles: []string{"user"}}, nil
}

// handoffRoutes serves home rails from real storage. Ports the rails never
// reach are placeholders that panic if a request touches them.
func handoffRoutes(t *testing.T, database *storage.Database, store httpapi.HomeRailsStore, issuer string) http.Handler {
	t.Helper()
	lifecycle, err := filelifecycle.New(database, filelifecycle.Config{})
	if err != nil {
		t.Fatal(err)
	}
	assets, err := assetstore.New(context.Background(), "", assetstore.Config{})
	if err != nil {
		t.Fatal(err)
	}
	handler, err := httpapi.New(httpapi.Dependencies{
		Identity:       handoffPrincipal{},
		Authentication: httpapi.AuthenticationCapabilities{OIDCConfigured: true, OIDCIssuer: issuer},
		HomeRails:      store,
		Audit:          database, ClientPolicies: database, Libraries: database, AccountScope: database, LibrarySources: database,
		Scenes: database, Catalog: catalogread.New(database), TimedActions: database, Discovery: database,
		Entities: database, ImageGalleries: database, Artwork: database, Metadata: database, Dedupe: database,
		JobRecords: database, PlaybackSessions: database, PerformanceJourneys: database,
		ExtensionProposals: database, FileLifecycle: lifecycle, ManagedAssets: assets,
		InspectionNotifier: func() {}, LibrarySourceRemoved: func(string) {}, PlaybackStartup: playback.NewStartupTracker(),
		LibraryScans: unusedLibraryScans{}, StashImports: unusedStashImports{},
		StudioRefreshes: unusedStudioRefreshes{}, MatchReview: unusedMatchReview{},
		MatchEvidence: unusedMatchEvidence{},
		MetadataSetup: unusedMetadataSetup{}, DedupeDiscovery: unusedDedupeDiscovery{}, Jobs: unusedJobs{},
		LibraryRefreshes: unusedLibraryRefreshes{},
		Assisted:         unusedAssisted{}, PlaybackPlanner: unusedPlaybackPlanner{}, PluginCatalog: unusedPluginCatalog{},
	})
	if err != nil {
		t.Fatal(err)
	}
	return handler.Routes()
}

type (
	unusedLibraryScans     struct{ httpapi.LibraryScanService }
	unusedStashImports     struct{ httpapi.StashImportService }
	unusedStudioRefreshes  struct{ httpapi.StudioRefreshService }
	unusedMatchReview      struct{ httpapi.MatchReviewService }
	unusedMatchEvidence    struct{ httpapi.MatchEvidenceService }
	unusedLibraryRefreshes struct{ httpapi.LibraryRefreshService }
	unusedMetadataSetup    struct{ httpapi.MetadataSetupService }
	unusedDedupeDiscovery  struct{ httpapi.DedupeDiscoveryService }
	unusedJobs             struct{ httpapi.JobService }
	unusedAssisted         struct{ httpapi.AssistedService }
	unusedPlaybackPlanner  struct{ httpapi.PlaybackPlanner }
	unusedPluginCatalog    struct{ httpapi.PluginCatalog }
)

func performHandoffRequest(t *testing.T, routes http.Handler, method, target string, want int) map[string]any {
	t.Helper()
	response := httptest.NewRecorder()
	routes.ServeHTTP(response, httptest.NewRequest(method, target, nil))
	if response.Code != want {
		t.Fatalf("%s %s: got %d %s", method, target, response.Code, response.Body.String())
	}
	decoded := map[string]any{}
	if response.Body.Len() > 0 {
		if err := json.Unmarshal(response.Body.Bytes(), &decoded); err != nil {
			t.Fatal(err)
		}
	}
	return decoded
}

func openDatabaseWithLegacyResume(t *testing.T, ctx context.Context, configuration config.Config, provider *memoryUserData) (*storage.Database, string, storage.Library, storage.Scene) {
	t.Helper()
	dsn := storagetest.DSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn, UserDataExporter: func(ctx context.Context, handoff storage.UserDataHandoff) error {
		return exportUserData(ctx, provider, configuration, handoff)
	}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Legacy rails"})
	if err != nil {
		t.Fatal(err)
	}
	source, err := database.CreateLibrarySource(ctx, storage.CreateLibrarySourceParams{
		LibraryID: library.ID, Name: "Legacy source", Kind: storage.LibrarySourceKindFilesystem,
		Locator: t.TempDir(), Enabled: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	if err := database.CommitObservedFiles(ctx, []storage.ObservedFile{{
		LibraryID: library.ID, SourceID: source.ID, RelativePath: "scene.mp4", SHA256: strings.Repeat("a", 64),
		Size: 42, ModifiedAt: now, ObservedAt: now,
	}}); err != nil {
		t.Fatal(err)
	}
	locations, err := database.ListFileLocations(ctx, library.ID)
	if err != nil || len(locations) != 1 {
		t.Fatalf("scene blob: %#v %v", locations, err)
	}
	graph, err := database.CreateCanonicalSceneGraph(ctx, storage.CreateCanonicalSceneGraphParams{
		LibraryID: library.ID, Title: "Legacy scene", Editions: []storage.CreateEditionParams{{Name: "Original",
			Presentations: []storage.CreatePresentationParams{{Kind: "flat", Projection: "rectilinear",
				StereoLayout: "mono", EyeOrder: "not_applicable", FlatViewMode: "native",
				Renditions: []storage.CreateRenditionParams{{BlobID: locations[0].BlobID, Label: "Original", DurationMS: 60000}},
			}}}},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := openRaw(t, dsn)
	defer raw.Close()
	if _, err := raw.ExecContext(ctx, `INSERT INTO home_rail_resume (subject, library_id, scene_id, position_ms, duration_ms, updated_at)
		VALUES ($1, $2, $3, 10000, 60000, '2026-10-01T00:00:00Z')`, "alice", library.ID, graph.Scene.ID); err != nil {
		t.Fatal(err)
	}
	return database, dsn, library, graph.Scene
}

// openRaw opens dsn directly, to write and read rows as an older server or
// an operator would.
func openRaw(t *testing.T, dsn string) *sql.DB {
	t.Helper()
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func assertResumeTable(t *testing.T, ctx context.Context, dsn string, present bool) {
	t.Helper()
	raw := openRaw(t, dsn)
	defer raw.Close()
	var tables int
	if err := raw.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.tables
		WHERE table_schema = current_schema() AND table_name = 'home_rail_resume'`).Scan(&tables); err != nil {
		t.Fatal(err)
	}
	if present && tables != 1 {
		t.Fatalf("home_rail_resume missing")
	}
	if !present && tables != 0 {
		t.Fatalf("home_rail_resume still present")
	}
}

type memoryUserData struct {
	mu        sync.Mutex
	enabled   bool
	fail      bool
	permanent bool
	release   chan struct{}
	started   chan struct{}
	imports   int
	attempts  int
	lookups   int
	seenCtx   context.Context
	resume    map[string][]userdata.Resume
	favorite  map[string][]userdata.Favorite
}

func (provider *memoryUserData) importAttempts() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.attempts
}

func (provider *memoryUserData) importCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.imports
}

func (provider *memoryUserData) setEnabled(enabled bool) {
	provider.mu.Lock()
	provider.enabled = enabled
	provider.mu.Unlock()
}

func (provider *memoryUserData) lookupCount() int {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	return provider.lookups
}

func (provider *memoryUserData) contextErr() error {
	provider.mu.Lock()
	seen := provider.seenCtx
	provider.mu.Unlock()
	if seen == nil {
		return nil
	}
	return seen.Err()
}

// prepareBlock publishes the channels the import waits on. The returned
// started channel is a snapshot, so the test can receive on it while the
// import clears the field under the provider lock.
func (provider *memoryUserData) prepareBlock() (started <-chan struct{}, unblock func()) {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	provider.release = make(chan struct{})
	provider.started = make(chan struct{})
	release := provider.release
	var once sync.Once
	return provider.started, func() {
		once.Do(func() { close(release) })
	}
}

func (provider *memoryUserData) Available(context.Context) error {
	provider.mu.Lock()
	defer provider.mu.Unlock()
	provider.lookups++
	if !provider.enabled {
		return userdata.ErrUnavailable
	}
	return nil
}

// Capabilities answers like the catalog over an undeclared provider.
func (provider *memoryUserData) Capabilities(ctx context.Context) userdata.Capabilities {
	return userdata.Capabilities{Available: provider.Available(ctx) == nil}
}

func (provider *memoryUserData) Invoke(ctx context.Context, subject, _ string, request userdata.Request) (userdata.Result, error) {
	if err := provider.waitForRelease(ctx); err != nil {
		return userdata.Result{}, err
	}
	provider.mu.Lock()
	defer provider.mu.Unlock()
	if !provider.enabled {
		return userdata.Result{}, userdata.ErrUnavailable
	}
	if provider.resume == nil {
		provider.resume = map[string][]userdata.Resume{}
		provider.favorite = map[string][]userdata.Favorite{}
	}
	switch request.Operation {
	case userdata.OpGetClearGenerations:
		return userdata.Result{ClearGenerations: zeroClearGenerations()}, nil
	case userdata.OpImport:
		// The plugin takes an import only with the account's generations.
		if !userdata.Valid(request) {
			return userdata.Result{}, userdata.ErrInvalid
		}
		provider.attempts++
		if provider.permanent {
			return userdata.Result{}, fmt.Errorf("%w: resume import limit reached", userdata.ErrRejected)
		}
		if provider.fail {
			return userdata.Result{}, userdata.ErrUnavailable
		}
		provider.imports++
		provider.resume[subject] = append(provider.resume[subject], request.Resume...)
		provider.favorite[subject] = append(provider.favorite[subject], request.Favorites...)
		return userdata.Result{}, nil
	case userdata.OpListContinue:
		return userdata.Result{Resume: provider.resume[subject]}, nil
	case userdata.OpListFavorites:
		return userdata.Result{Favorites: provider.favorite[subject]}, nil
	default:
		return userdata.Result{}, nil
	}
}

func (provider *memoryUserData) waitForRelease(ctx context.Context) error {
	provider.mu.Lock()
	provider.seenCtx = ctx
	enabled := provider.enabled
	started := provider.started
	if started != nil {
		provider.started = nil
	}
	release := provider.release
	provider.mu.Unlock()
	if !enabled || started == nil {
		return nil
	}
	close(started)
	select {
	case <-release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

type fixedCapabilities struct {
	memoryUserData
	capabilities userdata.Capabilities
}

func (provider *fixedCapabilities) Capabilities(context.Context) userdata.Capabilities {
	return provider.capabilities
}

// While the legacy import runs, system info keeps reporting plugin activation
// (browser storage still works) but no server capability, as it did when HTTP
// combined the extension list with the gated provider lookup.
func TestUserDataHandoffGateKeepsOnlyActivationInCapabilities(t *testing.T) {
	full := userdata.Capabilities{Enabled: true, Available: true, Sync: true, MeasuredHistory: true, RecommendationFeedback: true}
	provider := &fixedCapabilities{capabilities: full}
	handoff := &userDataHandoff{provider: provider}
	if got := handoff.Capabilities(context.Background()); got != full {
		t.Fatalf("an open gate passes capabilities through: %#v", got)
	}
	handoff.running = true
	if got := handoff.Capabilities(context.Background()); got != (userdata.Capabilities{Enabled: true}) {
		t.Fatalf("a running handoff gates server capabilities: %#v", got)
	}
	if err := handoff.Available(context.Background()); !errors.Is(err, userdata.ErrUnavailable) {
		t.Fatalf("a running handoff is unavailable: %v", err)
	}
	if got := (&userDataHandoff{}).Capabilities(context.Background()); got != (userdata.Capabilities{}) {
		t.Fatalf("no provider has no capabilities: %#v", got)
	}
}
