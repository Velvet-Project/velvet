package storage

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"
)

func TestLegacyPluginIDRecordsMoveToTheCurrentID(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Rename"})
	if err != nil {
		t.Fatal(err)
	}
	const legacy, current, other = "app.velvet.metadata.fixture", "app.velvetproject.metadata.fixture", "com.example.metadata"
	providers := map[string]MetadataProvider{}
	for key, pluginID := range map[string]string{"fixture": legacy, "other": other} {
		provider, err := database.CreateMetadataProviderWithCredential(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
			Key: key, Name: key, Version: "1", Adapter: MetadataProviderAdapterMarkerFeed,
			Endpoint: "https://provider.example", AllowedFields: []string{"marker_set"}}, "nonce-"+key, "ciphertext-"+key,
			"operator", true)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET adapter_kind='plugin', plugin_id=?
			WHERE id=?`), pluginID, provider.ID); err != nil {
			t.Fatal(err)
		}
		providers[key] = provider
	}
	job, _, err := database.CreateJob(ctx, CreateJobParams{LibraryID: library.ID, Type: JobTypeExtensionTask,
		OwnerExtensionID: legacy, MaxAttempts: 1, ProgressTotal: 1, ProgressUnit: "task", RequestJSON: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	performer, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: library.ID,
		Kind: CatalogEntityPerformer, Name: "Person"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO extension_relationship_proposals
		(id,extension_id,library_id,target_kind,target_id,entity_id,detection_id,evidence_digest,confidence,separation,
		status,created_at,updated_at) VALUES ('proposal-1',?,?,'image','image-1',?,'face-1',?,0.9,0.2,'review_required',
		'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z')`), legacy, library.ID, performer.ID, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	for _, extensionID := range []string{legacy, "*"} {
		if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO catalog_manual_relationship_rejections
			(extension_id,target_kind,target_id,entity_id,created_at) VALUES (?,'image','image-1',?,'2026-01-01T00:00:00Z')`),
			extensionID, performer.ID); err != nil {
			t.Fatal(err)
		}
	}

	for range 2 {
		if err := database.MigrateLegacyPluginIDs(ctx); err != nil {
			t.Fatal(err)
		}
	}

	moved, err := database.GetMetadataProvider(ctx, providers["fixture"].ID)
	if err != nil || moved.PluginID != current || moved.SecretReference != providers["fixture"].SecretReference {
		t.Fatalf("provider did not move: %#v %v", moved, err)
	}
	nonce, ciphertext, _, err := database.GetMetadataProviderCredential(ctx, moved.SecretReference)
	if err != nil || nonce != "nonce-fixture" || ciphertext != "ciphertext-fixture" {
		t.Fatalf("provider credential did not follow: %q %q %v", nonce, ciphertext, err)
	}
	untouched, err := database.GetMetadataProvider(ctx, providers["other"].ID)
	if err != nil || untouched.PluginID != other {
		t.Fatalf("another plugin's provider changed: %#v %v", untouched, err)
	}
	loaded, err := database.GetJob(ctx, library.ID, job.ID)
	if err != nil || loaded.OwnerExtensionID != current {
		t.Fatalf("job owner did not move: %#v %v", loaded, err)
	}
	proposals, err := database.ListExtensionRelationshipProposals(ctx, library.ID, current, "review_required", 10)
	if err != nil || len(proposals) != 1 {
		t.Fatalf("proposals did not move: %#v %v", proposals, err)
	}
	counts := map[string]int{}
	rows, err := database.sql.QueryContext(ctx, `SELECT extension_id FROM catalog_manual_relationship_rejections`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		counts[id]++
	}
	_ = rows.Close()
	if counts[current] != 1 || counts["*"] != 1 || counts[legacy] != 0 {
		t.Fatalf("rejections: %v", counts)
	}
}

// insertOwnedJobs adds count finished jobs of an owner, and their library if there is none yet.
func insertOwnedJobs(t *testing.T, database *Database, libraryID, owner, prefix string, count int) {
	t.Helper()
	if _, err := database.sql.ExecContext(context.Background(), `INSERT INTO libraries (id,name,name_key,created_at,updated_at)
		VALUES ($1::text,'Jobs '||$1::text,'jobs '||$1::text,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z') ON CONFLICT (id) DO NOTHING`,
		libraryID); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(context.Background(), `INSERT INTO operational_jobs
		(id,library_id,job_type,owner_extension_id,status,progress_current,progress_total,progress_unit,attempt,max_attempts,
		lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,updated_unix_nano,created_at,updated_at)
		SELECT $3::text||n,$1::text,CASE WHEN $2::text='' THEN 'generated_asset' ELSE 'extension_task' END,$2::text,'succeeded',1,1,'task',1,1,
		'','{}','{}','','',1,n,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,$4::int) n`,
		libraryID, owner, prefix, count); err != nil {
		t.Fatal(err)
	}
}

func jobOwners(t *testing.T, database *Database) map[string]int {
	t.Helper()
	rows, err := database.sql.QueryContext(context.Background(), `SELECT library_id||'/'||owner_extension_id,COUNT(*)
		FROM operational_jobs WHERE owner_extension_id<>'' GROUP BY 1`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	owners := map[string]int{}
	for rows.Next() {
		var owner string
		var count int
		if err := rows.Scan(&owner, &count); err != nil {
			t.Fatal(err)
		}
		owners[owner] = count
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return owners
}

func TestLegacyJobOwnersAreFoundWithoutReadingTheJobTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := Open(ctx, Config{DSN: testDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if owners := jobOwners(t, database); len(owners) != 0 {
		t.Fatalf("a new database has owned jobs: %v", owners)
	}
	if err := database.MigrateLegacyPluginIDs(ctx); err != nil {
		t.Fatalf("no jobs at all: %v", err)
	}
	// One library's ID is empty, one sorts first and one last.
	insertOwnedJobs(t, database, "library-b", "", "plain-", 30_000)
	insertOwnedJobs(t, database, "library-a", "", "early-", 500)
	insertOwnedJobs(t, database, "library-a", "app.velvet.one", "a1-", 3)
	insertOwnedJobs(t, database, "library-a", "com.example.tool", "a2-", 2)
	insertOwnedJobs(t, database, "library-b", "app.velvet.one", "b1-", 1)
	insertOwnedJobs(t, database, "library-b", "app.velvetproject.two", "b2-", 2)
	insertOwnedJobs(t, database, "library-b", "app.velvetx.tool", "b3-", 1)
	insertOwnedJobs(t, database, "", "app.velvet.two", "e-", 1)
	insertOwnedJobs(t, database, "zz", "app.velvet.zz", "z-", 1)
	if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE operational_jobs`); err != nil {
		t.Fatal(err)
	}
	// Pruning leaves the entries of the oldest jobs behind until the next vacuum.
	if _, err := database.sql.ExecContext(ctx, `ALTER TABLE operational_jobs SET (autovacuum_enabled=false)`); err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, `DELETE FROM operational_jobs WHERE id LIKE 'plain-%' AND updated_unix_nano<=20000`); err != nil {
		t.Fatal(err)
	}

	var found []string
	rows, err := database.sql.QueryContext(ctx, legacyJobOwnersSQL)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			t.Fatal(err)
		}
		found = append(found, id)
	}
	if err := errors.Join(rows.Err(), rows.Close()); err != nil {
		t.Fatal(err)
	}
	slices.Sort(found)
	if want := []string{"app.velvet.one", "app.velvet.two", "app.velvet.zz"}; !slices.Equal(found, want) {
		t.Fatalf("legacy owners %v, want %v", found, want)
	}
	var pages float64
	if err := database.sql.QueryRowContext(ctx, `SELECT relpages FROM pg_class WHERE relname='operational_jobs'`).Scan(&pages); err != nil {
		t.Fatal(err)
	}
	for _, cost := range randomPageCosts {
		scan := explainSearchAtPageCost(t, database, cost, legacyJobOwnersSQL, nil)
		if scan.rows["operational_jobs"] > 20 || scan.buffers > 100 || pages < 5*scan.buffers {
			t.Fatalf("page cost %s: read %v rows and %v pages of a table of %v pages", cost, scan.rows["operational_jobs"], scan.buffers, pages)
		}
	}

	// Moving reads a library's jobs of that plugin only, also in the library with the long queue.
	for library, jobs := range map[string]float64{"library-b": 1, "zz": 0} {
		for _, cost := range randomPageCosts {
			scan := explainSearchAtPageCost(t, database, cost, moveJobOwnerSQL, []any{"app.velvetproject.one", "app.velvet.one", library})
			t.Logf("move in %q, page cost %s: %v rows, %v pages", library, cost, scan.rows["operational_jobs"], scan.buffers)
			if scan.rows["operational_jobs"] > jobs || scan.buffers > 100 {
				t.Fatalf("page cost %s: moving %v jobs in %q read %v rows and %v pages", cost, jobs, library,
					scan.rows["operational_jobs"], scan.buffers)
			}
		}
	}

	// A start that is stopped before the move changes nothing. The next one finishes, and another finds nothing.
	stopped, stop := context.WithCancel(ctx)
	stop()
	if err := database.MigrateLegacyPluginIDs(stopped); !errors.Is(err, context.Canceled) {
		t.Fatalf("stopped move: %v", err)
	}
	// One that is stopped between two IDs has moved the first.
	if err := database.RenameExtensionData(ctx, "app.velvet.one", "app.velvetproject.one"); err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"library-a/app.velvetproject.one": 3, "library-a/com.example.tool": 2,
		"library-b/app.velvetproject.one": 1, "library-b/app.velvetproject.two": 2, "library-b/app.velvetx.tool": 1,
		"/app.velvetproject.two": 1, "zz/app.velvetproject.zz": 1}
	for range 2 {
		if err := database.MigrateLegacyPluginIDs(ctx); err != nil {
			t.Fatal(err)
		}
		if owners := jobOwners(t, database); !maps.Equal(owners, want) {
			t.Fatalf("owners %v, want %v", owners, want)
		}
	}
}

// The table is never read as a whole, whatever its shape, with or without statistics. What is read grows with the
// pairs of library and owner, not with the jobs.
func TestLegacyJobOwnersPlan(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, test := range []struct {
		name  string
		pairs float64
		fill  func(*testing.T, *Database)
	}{
		{"no jobs", 0, func(*testing.T, *Database) {}},
		{"one library", 1, func(t *testing.T, database *Database) {
			insertOwnedJobs(t, database, "only", "", "job-", 20_000)
		}},
		{"many libraries and owners", 150, func(t *testing.T, database *Database) {
			for library := range 50 {
				insertOwnedJobs(t, database, "library-"+strconv.Itoa(library), "", "", 0)
			}
			if _, err := database.sql.ExecContext(ctx, `INSERT INTO operational_jobs
				(id,library_id,job_type,owner_extension_id,status,progress_current,progress_total,progress_unit,attempt,max_attempts,
				lease_owner,result_json,request_json,error_code,error_message,next_event_sequence,updated_unix_nano,created_at,updated_at)
				SELECT 'many-'||n,'library-'||n%50,'extension_task','com.example.tool-'||n%30,'succeeded',1,1,'task',1,1,
				'','{}','{}','','',1,n,'2026-01-01T00:00:00Z','2026-01-01T00:00:00Z' FROM generate_series(1,30000) n`); err != nil {
				t.Fatal(err)
			}
		}},
	} {
		t.Run(test.name, func(t *testing.T) {
			t.Parallel()
			database, err := Open(ctx, Config{DSN: testDSN(t)})
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = database.Close() })
			if _, err := database.sql.ExecContext(ctx, `ALTER TABLE operational_jobs SET (autovacuum_enabled=false)`); err != nil {
				t.Fatal(err)
			}
			test.fill(t, database)
			for _, statistics := range []bool{false, true} {
				if statistics {
					if _, err := database.sql.ExecContext(ctx, `VACUUM ANALYZE operational_jobs`); err != nil {
						t.Fatal(err)
					}
				}
				for _, cost := range randomPageCosts {
					scan := explainSearchAtPageCost(t, database, cost, legacyJobOwnersSQL, nil)
					t.Logf("statistics %v, page cost %s: %v rows, %v pages", statistics, cost, scan.rows["operational_jobs"], scan.buffers)
					if scan.rows["operational_jobs"] > test.pairs+1 || scan.buffers > 6*test.pairs+20 {
						t.Errorf("statistics %v, page cost %s: read %v rows and %v pages for %v pairs", statistics, cost,
							scan.rows["operational_jobs"], scan.buffers, test.pairs)
					}
				}
			}
		})
	}
}
