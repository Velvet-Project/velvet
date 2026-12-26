package storage

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"
)

// throughJavaScript is the revision a browser sends back: JSON.parse rounds it
// to a double and JSON.stringify writes that double's shortest digits.
func throughJavaScript(t *testing.T, revision int64) int64 {
	t.Helper()
	double, err := strconv.ParseFloat(strconv.FormatInt(revision, 10), 64)
	if err != nil {
		t.Fatal(err)
	}
	back, err := strconv.ParseInt(strconv.FormatFloat(double, 'f', -1, 64), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return back
}

func TestClientPolicyRevisionsSurviveABrowser(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	save := func(expected int64) (ClientPolicyScope, error) {
		return database.UpsertClientPolicyScope(ctx, "production", "installation", "default", ClientPolicyPatch{CastingAllowed: new(true)}, expected)
	}
	read := func() int64 {
		t.Helper()
		scopes, err := database.ListClientPolicyScopes(ctx, "production")
		if err != nil || len(scopes) != 1 {
			t.Fatalf("scopes=%v err=%v", scopes, err)
		}
		policy, err := database.ResolveClientPolicy(ctx, ClientPolicyContext{Environment: "production"})
		if err != nil || policy.Revision != scopes[0].Revision {
			t.Fatalf("effective revision %d, scope revision %d, err=%v", policy.Revision, scopes[0].Revision, err)
		}
		return scopes[0].Revision
	}
	if _, err := save(0); err != nil {
		t.Fatal(err)
	}

	for name, stored := range map[string]int64{
		"written by an earlier release": 1798288354950374123,
		// Every save now lands on the "clock is behind" path.
		"ahead of the clock": time.Now().Add(time.Hour).UnixNano()/1000*1000 + 999,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE client_policy_scopes SET revision=?`), stored); err != nil {
				t.Fatal(err)
			}
			previous := read()
			for range 3 {
				saved, err := save(throughJavaScript(t, previous))
				if err != nil {
					t.Fatalf("save over revision %d as a browser sends it: %v", previous, err)
				}
				if saved.Revision <= stored || saved.Revision != read() || throughJavaScript(t, saved.Revision) != saved.Revision {
					t.Fatalf("revision %d after %d is not a later one a browser keeps", saved.Revision, stored)
				}
				if _, err := save(throughJavaScript(t, previous)); !errors.Is(err, ErrClientPolicyConflict) {
					t.Fatalf("a save over the replaced revision: %v", err)
				}
				previous = saved.Revision
			}
		})
	}
}

func TestClientPolicyRefusesTheLaterOfTwoSavesAtOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, step := range []struct{ name, earlier string }{
		{"first policy", `INSERT INTO client_policy_scopes
			(environment,scope_kind,scope_id,policy_json,revision,created_at,updated_at)
			VALUES ('production','installation','default','{"castingAllowed":false}',1798288354950374000,'2026-12-26T00:00:00Z','2026-12-26T00:00:00Z')`},
		{"replacing one", `UPDATE client_policy_scopes SET revision=revision+1000`},
	} {
		t.Run(step.name, func(t *testing.T) {
			scopes, err := database.ListClientPolicyScopes(ctx, "production")
			if err != nil {
				t.Fatal(err)
			}
			var expected int64
			if len(scopes) == 1 {
				expected = scopes[0].Revision
			}
			// The earlier save has written but not committed when the later one reads.
			earlier, err := database.sql.BeginTx(ctx, nil)
			if err != nil {
				t.Fatal(err)
			}
			defer earlier.Rollback()
			var pid int
			if err := earlier.QueryRowContext(ctx, `SELECT pg_backend_pid()`).Scan(&pid); err != nil {
				t.Fatal(err)
			}
			if _, err := earlier.ExecContext(ctx, step.earlier); err != nil {
				t.Fatal(err)
			}
			later := make(chan error, 1)
			waiting, stopWaiting := context.WithCancel(ctx)
			defer stopWaiting()
			go func() {
				_, err := database.UpsertClientPolicyScope(ctx, "production", "installation", "default",
					ClientPolicyPatch{CastingAllowed: new(true)}, expected)
				later <- err
				stopWaiting()
			}()
			if !waitUntilBlockedBy(t, waiting, database, pid) {
				t.Fatalf("the later save never waited for the earlier one: %v", <-later)
			}
			if err := earlier.Commit(); err != nil {
				t.Fatal(err)
			}
			if err := <-later; !errors.Is(err, ErrClientPolicyConflict) {
				t.Fatalf("the later save was not refused: %v", err)
			}
		})
	}
}
