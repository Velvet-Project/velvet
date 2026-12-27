package storage_test

import (
	"context"
	"database/sql"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestPostgresIdentityAliasConcurrentReview(t *testing.T) {
	for _, decision := range []string{storage.MetadataMatchUnmatched, storage.MetadataMatchKeepSeparate} {
		for _, operation := range []string{"link", "refresh"} {
			t.Run(decision+"/"+operation, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
				defer cancel()
				database, raw := openPostgresConcurrencyFixture(t, ctx)
				library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "Concurrent identity"})
				if err != nil {
					t.Fatal(err)
				}
				performer, err := database.CreateCatalogEntity(ctx, storage.CreateCatalogEntityParams{
					LibraryID: library.ID, Kind: storage.CatalogEntityPerformer, Name: "Review target"})
				if err != nil {
					t.Fatal(err)
				}
				provider, err := database.CreateMetadataProvider(ctx, storage.CreateMetadataProviderParams{
					LibraryID: library.ID, Key: "babepedia", Name: "Website", Version: "1",
					Adapter: storage.MetadataProviderAdapterPlugin, PluginID: storage.MetadataBabepediaPluginID,
					Endpoint: "https://www.babepedia.com", AllowedFields: []string{"external_alias"}})
				if err != nil {
					t.Fatal(err)
				}
				input := storage.MetadataMatchCandidateInput{ExternalID: "review-target", DisplayName: "Review target", EvidenceJSON: []byte(`{}`)}
				candidates, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
					[]storage.MetadataMatchCandidateInput{input}, time.Now().UTC())
				if err != nil || len(candidates) != 1 {
					t.Fatalf("seed pending candidate: %+v %v", candidates, err)
				}
				trigger := "BEFORE INSERT ON catalog_entity_aliases FOR EACH ROW"
				if operation == "refresh" {
					// Statement triggers run before row locks; review does not update
					// display_name, so only the actual refresh pauses here.
					trigger = "BEFORE UPDATE OF display_name ON metadata_provider_match_candidates FOR EACH STATEMENT"
				}
				table := "catalog_entity_aliases"
				if operation == "refresh" {
					table = "metadata_provider_match_candidates"
				}
				release, paused := postgresWriteBarrier(t, ctx, raw, table, trigger)
				automatic := make(chan error, 1)
				go func() {
					if operation == "refresh" {
						_, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
							[]storage.MetadataMatchCandidateInput{input}, time.Now().UTC())
						automatic <- err
						return
					}
					added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, input.ExternalID)
					if err == nil && !added {
						err = errors.New("paused automatic link did not insert")
					}
					automatic <- err
				}()
				automaticPID := paused()
				reviewed := make(chan error, 1)
				go func() {
					_, err := database.ReviewMetadataMatchCandidate(ctx, provider.ID, candidates[0].ID, decision, "operator")
					reviewed <- err
				}()
				// Baseline review commits while the write is paused. With serialization,
				// observe review waiting on the automatic operation before releasing it.
				if postgresCompletedOrBlocked(t, ctx, raw, reviewed, automaticPID) {
					t.Log("review committed before automatic write was released")
				} else {
					t.Log("review waited for the automatic transaction; releasing write")
				}
				release()
				awaitPostgresOperation(t, ctx, automatic, "automatic "+operation)
				awaitPostgresOperation(t, ctx, reviewed, "review")
				got, err := database.GetMetadataMatchDecision(ctx, provider.ID, performer.ID, input.ExternalID)
				if err != nil || got != decision {
					t.Fatalf("review decision not retained: %q %v", got, err)
				}
				graph, err := database.GetCatalogEntityGraph(ctx, performer.ID)
				if err != nil || len(graph.Aliases) != 0 {
					t.Fatalf("both transactions committed but rejected alias persisted: %+v %v", graph.Aliases, err)
				}
				// Refresh must preserve negative authority even when the provider stops
				// offering the identity (item 13), while another identity still links.
				input.Unavailable = true
				if _, err := database.UpsertMetadataMatchCandidates(ctx, provider.ID, performer.ID, "performer",
					[]storage.MetadataMatchCandidateInput{input}, time.Now().UTC()); err != nil {
					t.Fatal(err)
				}
				if added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, input.ExternalID); err != nil || added {
					t.Fatalf("unavailable rejection relinked: %v %v", added, err)
				}
				if added, err := database.LinkMetadataIdentityAlias(ctx, provider.ID, performer.ID, "ordinary-control"); err != nil || !added {
					t.Fatalf("ordinary alias control failed: %v %v", added, err)
				}
				graph, err = database.GetCatalogEntityGraph(ctx, performer.ID)
				if err != nil || len(graph.Aliases) != 1 || graph.Aliases[0].ExternalID != "ordinary-control" {
					t.Fatalf("ordinary alias did not persist: %+v %v", graph.Aliases, err)
				}
			})
		}
	}
}

func openPostgresConcurrencyFixture(t *testing.T, ctx context.Context) (*storage.Database, *sql.DB) {
	t.Helper()
	dsn := isolatedPostgresDSN(t)
	database, err := storage.Open(ctx, storage.Config{DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	raw, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = raw.Close() })
	var version, isolation string
	if err := raw.QueryRowContext(ctx, `SELECT version(), current_setting('transaction_isolation')`).Scan(&version, &isolation); err != nil {
		t.Fatal(err)
	}
	t.Logf("%s; isolation=%s", version, isolation)
	if isolation != "read committed" {
		t.Fatalf("fixture requires Read Committed, got %s", isolation)
	}
	return database, raw
}

// A test-only trigger pauses the real write after its preceding decision read.
// It changes no row values and leaves foreign keys and all transaction work on.
func postgresWriteBarrier(t *testing.T, ctx context.Context, raw *sql.DB, table, trigger string) (release func(), paused func() int) {
	t.Helper()
	const key = 140019
	controller, err := raw.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := controller.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, key); err != nil {
		_ = controller.Close()
		t.Fatal(err)
	}
	released := false
	release = func() {
		t.Helper()
		if released {
			return
		}
		released = true
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_, err := controller.ExecContext(cleanupCtx, `SELECT pg_advisory_unlock($1)`, key)
		_ = controller.Close()
		if err != nil {
			t.Errorf("release write barrier: %v", err)
		}
	}
	t.Cleanup(release)
	name := "test_pause_write_" + strconv.FormatInt(time.Now().UnixNano(), 10)
	t.Cleanup(func() {
		release()
		cleanupCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		if _, err := raw.ExecContext(cleanupCtx, `DROP TRIGGER IF EXISTS `+name+` ON `+table+`; DROP FUNCTION IF EXISTS `+name+`() `); err != nil {
			t.Errorf("remove test write barrier: %v", err)
		}
	})
	_, err = raw.ExecContext(ctx, `CREATE FUNCTION `+name+`() RETURNS trigger LANGUAGE plpgsql AS $$
		BEGIN PERFORM pg_advisory_xact_lock(140019); RETURN NEW; END $$;
		CREATE TRIGGER `+name+` `+trigger+` EXECUTE FUNCTION `+name+`() `)
	if err != nil {
		t.Fatal(err)
	}
	paused = func() int {
		t.Helper()
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		for {
			var pid int
			err := raw.QueryRowContext(ctx, `SELECT pid FROM pg_locks WHERE locktype='advisory'
				AND objid=$1 AND NOT granted
				AND database=(SELECT oid FROM pg_database WHERE datname=current_database())`, key).Scan(&pid)
			if err == nil {
				return pid
			}
			if err != sql.ErrNoRows {
				t.Fatal(err)
			}
			select {
			case <-ctx.Done():
				t.Fatal("real write did not reach advisory barrier: ", ctx.Err())
			case <-ticker.C:
			}
		}
	}
	return release, paused
}

// Returns a consumed completion to the channel so callers always join both
// operations. A lock wait determines when to release the barrier, never success.
func postgresCompletedOrBlocked(t *testing.T, ctx context.Context, raw *sql.DB, done chan error, blocker int) bool {
	t.Helper()
	ticker := time.NewTicker(10 * time.Millisecond)
	defer ticker.Stop()
	for {
		select {
		case err := <-done:
			done <- err
			return true
		case <-ctx.Done():
			t.Fatal("operation neither completed nor waited on paused transaction: ", ctx.Err())
		case <-ticker.C:
			var waiting bool
			if err := raw.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity
				WHERE datname=current_database() AND wait_event_type='Lock' AND $1=ANY(pg_blocking_pids(pid)))`, blocker).Scan(&waiting); err != nil {
				t.Fatal(err)
			}
			if waiting {
				return false
			}
		}
	}
}

func awaitPostgresOperation(t *testing.T, ctx context.Context, done <-chan error, name string) {
	t.Helper()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("%s did not complete successfully: %v", name, err)
		}
	case <-ctx.Done():
		t.Fatalf("%s did not complete: %v", name, ctx.Err())
	}
}
