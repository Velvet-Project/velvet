package storage

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"testing"
	"time"
)

// upgradeTestConfig opens an empty database of the test's own, so Open runs
// every migration as an upgrade does.
func upgradeTestConfig(t *testing.T) Config {
	t.Helper()
	return Config{DSN: emptyTestDSN(t)}
}

// openUpgraded opens a new database through every migration and waits for the search indexes Open builds in
// the background: their lock waits and ANALYZE would otherwise show up in what a test observes.
func openUpgraded(t *testing.T) *Database {
	t.Helper()
	database, err := Open(context.Background(), upgradeTestConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if err := database.AwaitSearchMatching(context.Background()); err != nil {
		t.Fatal(err)
	}
	return database
}

// builtInProviderRow is a provider as an install before the cutover stored it.
type builtInProviderRow struct {
	params    CreateMetadataProviderParams
	adapter   string
	approvals string
}

func TestBuiltInTMDBAndStashBoxProvidersMoveToTheirPluginsKeepingEverything(t *testing.T) {
	t.Parallel()
	testBuiltInProvidersMoveToTheirPlugins(t, upgradeTestConfig(t))
}

func testBuiltInProvidersMoveToTheirPlugins(t *testing.T, config Config) {
	ctx := context.Background()
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	accepted := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	presetApproval := `[{"host":"stashdb.org","role":"endpoint","approvedAt":"2026-10-10T00:00:00Z","approvedBy":"system:preset"}]`
	rows := map[string]builtInProviderRow{
		// A preset connection an earlier upgrade already approved in part.
		"stashdb": {adapter: "stash_box", approvals: presetApproval, params: CreateMetadataProviderParams{
			Key: "stashdb", Endpoint: "https://stashdb.org/graphql", ContentProfile: MetadataContentProfileAdult,
			ImageHosts:    []string{"stashdb.org", "images.stashdb.org"},
			AllowedFields: []string{"external_alias", "name", "images", "performer_image_set"}, IncludeFingerprints: true,
			IncludeDrafts: true, RequestBudget: 7, RefreshIntervalHours: 48}},
		"theporndb": {adapter: "stash_box", approvals: `[]`, params: CreateMetadataProviderParams{
			Key: "theporndb", Endpoint: "https://theporndb.net/graphql", ContentProfile: MetadataContentProfileAdult,
			ImageHosts: []string{"theporndb.net", "cdn.theporndb.net"}, AllowedFields: []string{"external_alias", "name", "title"}}},
		"tmdb": {adapter: "tmdb", approvals: `[]`, params: CreateMetadataProviderParams{
			Key: "tmdb", Endpoint: "https://api.themoviedb.org/3", ContentProfile: MetadataContentProfileGeneral,
			TermsAcceptedAt: &accepted, ImageHosts: []string{"image.tmdb.org"},
			AllowedFields: []string{"external_alias", "name", "overview"}}},
		// A custom stash-box endpoint the administrator configured: the
		// built-in adapter reached it, so its plugin may too, but its own
		// image hosts wait for an administrator.
		"box": {adapter: "stash_box", approvals: `[]`, params: CreateMetadataProviderParams{
			Key: "stash-box:box.example.org", Endpoint: "https://box.example.org/graphql",
			ContentProfile: MetadataContentProfileAdult, ImageHosts: []string{"images.box.example.org"},
			AllowedFields: []string{"external_alias", "name"}}},
	}
	ids := map[string]string{}
	for name, row := range rows {
		params := row.params
		params.LibraryID, params.Name, params.Version = library.ID, name, name+"-v1"
		params.Adapter = MetadataProviderAdapterCustomJSON
		params.Timeout, params.MaxRetries, params.MaxResultBytes = 3*time.Second, 2, 32<<10
		provider, err := database.CreateMetadataProviderWithCredential(ctx, params, "nonce-"+name, "ciphertext-"+name,
			"operator", true)
		if err != nil {
			t.Fatalf("create %s: %v", name, err)
		}
		// Rewrite the row as the built-in adapter stored it.
		if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE metadata_providers SET adapter_kind=?, plugin_id='',
			approved_hosts_json=? WHERE id=?`), row.adapter, row.approvals, provider.ID); err != nil {
			t.Fatal(err)
		}
		ids[name] = provider.ID
		seedProviderHistory(t, ctx, database, library.ID, provider.ID, params.Key, name)
	}
	other, err := database.CreateMetadataProvider(ctx, CreateMetadataProviderParams{LibraryID: library.ID,
		Key: "feed", Name: "Feed", Version: "1", Adapter: MetadataProviderAdapterCustomJSON,
		Endpoint: "https://feed.example.org", AllowedFields: []string{"name"}})
	if err != nil {
		t.Fatal(err)
	}
	ids["feed"] = other.ID

	providerIDs := make([]string, 0, len(ids))
	for _, id := range ids {
		providerIDs = append(providerIDs, id)
	}
	before := providerDataSnapshot(t, ctx, database, providerIDs)
	beforeRows := map[string]map[string]string{}
	for name, id := range ids {
		beforeRows[name] = providerRowSnapshot(t, ctx, database, id)
	}

	removeCatalogEventAncestryForUpgrade(t, database)

	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`),
		migrationBuiltInMetadataPlugins); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })

	plugins := map[string]string{"stashdb": MetadataStashBoxPluginID, "theporndb": MetadataStashBoxPluginID,
		"box": MetadataStashBoxPluginID, "tmdb": MetadataTMDBPluginID}
	wantApprovals := map[string]string{
		"stashdb":   "stashdb.org|images.stashdb.org,stashdb.org",
		"theporndb": "theporndb.net|cdn.theporndb.net,theporndb.net",
		"tmdb":      "api.themoviedb.org|image.tmdb.org",
		"box":       "box.example.org|",
	}
	for name, pluginID := range plugins {
		provider, err := database.GetMetadataProvider(ctx, ids[name])
		if err != nil {
			t.Fatal(err)
		}
		if provider.Adapter != MetadataProviderAdapterPlugin || provider.PluginID != pluginID {
			t.Fatalf("%s did not move to its plugin: %q %q", name, provider.Adapter, provider.PluginID)
		}
		want := map[string]string{"stashdb": MetadataProviderAdapterStashBox, "theporndb": MetadataProviderAdapterStashBox,
			"box": MetadataProviderAdapterStashBox, "tmdb": MetadataProviderAdapterTMDB}[name]
		if provider.ClaimAdapter() != want {
			t.Fatalf("%s lost its Core claim semantics: %q", name, provider.ClaimAdapter())
		}
		endpoint, images := provider.ApprovedProviderHosts()
		if got := endpoint + "|" + strings.Join(images, ","); got != wantApprovals[name] {
			t.Fatalf("%s approvals = %q, want %q (%#v)", name, got, wantApprovals[name], provider.HostApprovals)
		}
		// Everything but how the provider fetches and what it may reach stays byte-for-byte.
		after := providerRowSnapshot(t, ctx, database, ids[name])
		for column, value := range beforeRows[name] {
			switch column {
			case "adapter_kind", "plugin_id", "approved_hosts_json":
				continue
			}
			if after[column] != value {
				t.Fatalf("%s column %s changed: %q -> %q", name, column, value, after[column])
			}
		}
		nonce, ciphertext, host, err := database.GetMetadataProviderCredential(ctx, provider.SecretReference)
		if err != nil || nonce != "nonce-"+name || ciphertext != "ciphertext-"+name ||
			host != metadataProviderEndpointHost(provider.Endpoint) {
			t.Fatalf("%s credential did not stay in Core's vault bound to its endpoint: %q %q %q %v",
				name, nonce, ciphertext, host, err)
		}
	}
	// The earlier preset grant keeps its original approver.
	stashdb, _ := database.GetMetadataProvider(ctx, ids["stashdb"])
	for _, approval := range stashdb.HostApprovals {
		if approval.Role == MetadataProviderHostEndpoint && approval.ApprovedBy != "system:preset" {
			t.Fatalf("existing approval was replaced: %#v", approval)
		}
		if approval.Role == MetadataProviderHostImage && approval.ApprovedBy != "system:migration" {
			t.Fatalf("migration approval is not attributed: %#v", approval)
		}
	}
	if untouched := providerRowSnapshot(t, ctx, database, ids["feed"]); fmt.Sprint(untouched) != fmt.Sprint(beforeRows["feed"]) {
		t.Fatalf("another provider changed:\n%v\n%v", beforeRows["feed"], untouched)
	}
	if after := providerDataSnapshot(t, ctx, database, providerIDs); after != before {
		t.Fatalf("provider history, schedules, aliases, claims, or candidates changed:\nbefore %s\nafter  %s", before, after)
	}

	// Running the migration again changes nothing.
	settled := providerDataSnapshot(t, ctx, database, providerIDs)
	settledRows := map[string]map[string]string{}
	for name, id := range ids {
		settledRows[name] = providerRowSnapshot(t, ctx, database, id)
	}
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`),
		migrationBuiltInMetadataPlugins); err != nil {
		t.Fatal(err)
	}
	if err := database.Close(); err != nil {
		t.Fatal(err)
	}
	database, err = Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if again := providerDataSnapshot(t, ctx, database, providerIDs); again != settled {
		t.Fatalf("rerunning the migration changed provider data")
	}
	for name, id := range ids {
		if again := providerRowSnapshot(t, ctx, database, id); fmt.Sprint(again) != fmt.Sprint(settledRows[name]) {
			t.Fatalf("rerunning the migration changed %s:\n%v\n%v", name, settledRows[name], again)
		}
	}
}

// seedProviderHistory gives a provider the state an install accumulates: an
// aliased entity, claims, review candidates, run history, and refresh
// schedules.
func seedProviderHistory(t *testing.T, ctx context.Context, database *Database, libraryID, providerID, key, name string) {
	t.Helper()
	entity, err := database.CreateCatalogEntity(ctx, CreateCatalogEntityParams{LibraryID: libraryID,
		Kind: CatalogEntityPerformer, Name: "Performer " + name,
		Aliases: []CreateCatalogEntityAliasParams{{Namespace: key, ExternalID: "remote-" + name}}})
	if err != nil {
		t.Fatalf("create %s entity: %v", name, err)
	}
	observed := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	if _, err := database.AccumulateMetadataClaims(ctx, providerID, entity.ID, []ProviderMetadataClaim{{Field: "name",
		ValueJSON: json.RawMessage(`"Performer ` + name + `"`), EvidenceJSON: json.RawMessage(`{"adapter":"built-in"}`),
		Confidence: 1, Authority: 50, ObservedAt: observed}}); err != nil {
		t.Fatalf("accumulate %s claims: %v", name, err)
	}
	// Seed historical performer candidates directly. Older releases allowed
	// TMDB candidates here, and the upgrade must preserve those rows even
	// though new TMDB requests are restricted to films.
	candidateID, err := newUUIDv7()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`INSERT INTO metadata_provider_match_candidates
        (id,provider_id,library_id,entity_id,entity_kind,external_id,display_name,evidence_json,review_status,
        available,reviewed_by,observed_at,reviewed_at,updated_at) VALUES (?,?,?,?,'performer',?,'Candidate',?,'pending',TRUE,'',?,NULL,?)`),
		candidateID, providerID, libraryID, entity.ID, "candidate-"+name, `{"images":[{"url":"https://images.example.org/a.jpg"}]}`, formatTime(observed), formatTime(observed)); err != nil {
		t.Fatalf("record %s candidates: %v", name, err)
	}
	if err := database.RecordMetadataProviderEvent(ctx, MetadataProviderEvent{ProviderID: providerID, LibraryID: libraryID,
		Action: MetadataProviderRunCompleted, Actor: "operator", EntityID: entity.ID,
		DetailJSON: json.RawMessage(`{"claimCount":1}`), OccurredAt: observed}); err != nil {
		t.Fatalf("record %s run: %v", name, err)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := database.queueMetadataRefreshBackfillTx(ctx, tx, providerID, libraryID, observed); err != nil {
		t.Fatalf("schedule %s refresh: %v", name, err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
}

// providerRowSnapshot reads every column of one provider row as text.
func providerRowSnapshot(t *testing.T, ctx context.Context, database *Database, id string) map[string]string {
	t.Helper()
	rows := queryRowsAsText(t, ctx, database, `SELECT * FROM metadata_providers WHERE id=?`, id)
	if len(rows) != 1 {
		t.Fatalf("provider %s rows = %d", id, len(rows))
	}
	return rows[0]
}

// providerDataSnapshot renders every row that references the providers, in
// every table with a provider_id column, plus all catalog entity aliases.
func providerDataSnapshot(t *testing.T, ctx context.Context, database *Database, providerIDs []string) string {
	t.Helper()
	tableQuery := `SELECT table_name FROM information_schema.tables WHERE table_schema=current_schema()
		AND table_type='BASE TABLE' ORDER BY table_name`
	tables := []string{}
	for _, row := range queryRowsAsText(t, ctx, database, tableQuery) {
		for _, name := range row {
			tables = append(tables, name)
		}
	}
	sort.Strings(tables)
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(providerIDs)), ",")
	arguments := make([]any, 0, len(providerIDs))
	for _, id := range providerIDs {
		arguments = append(arguments, id)
	}
	var snapshot strings.Builder
	counted := 0
	for _, table := range tables {
		if table == "metadata_providers" {
			continue
		}
		columns, err := database.tableColumns(ctx, database.sql, table)
		if err != nil {
			t.Fatal(err)
		}
		query := ""
		switch {
		case columns["provider_id"]:
			query = `SELECT * FROM ` + table + ` WHERE provider_id IN (` + placeholders + `)`
		case table == "catalog_entity_aliases":
			query = `SELECT * FROM ` + table
		default:
			continue
		}
		var queryArguments []any
		if strings.Contains(query, "?") {
			queryArguments = arguments
		}
		rendered := []string{}
		for _, row := range queryRowsAsText(t, ctx, database, query, queryArguments...) {
			rendered = append(rendered, fmt.Sprint(row))
		}
		sort.Strings(rendered)
		counted += len(rendered)
		fmt.Fprintf(&snapshot, "%s=%d%v;", table, len(rendered), rendered)
	}
	if counted == 0 {
		t.Fatal("provider snapshot is empty")
	}
	return snapshot.String()
}

func queryRowsAsText(t *testing.T, ctx context.Context, database *Database, query string, arguments ...any) []map[string]string {
	t.Helper()
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		t.Fatalf("query %q: %v", query, err)
	}
	defer rows.Close()
	columns, err := rows.Columns()
	if err != nil {
		t.Fatal(err)
	}
	result := []map[string]string{}
	for rows.Next() {
		values := make([]any, len(columns))
		pointers := make([]any, len(columns))
		for index := range values {
			pointers[index] = &values[index]
		}
		if err := rows.Scan(pointers...); err != nil {
			t.Fatal(err)
		}
		row := map[string]string{}
		for index, column := range columns {
			switch value := values[index].(type) {
			case []byte:
				row[column] = string(value)
			case time.Time:
				row[column] = value.UTC().Format(time.RFC3339Nano)
			default:
				row[column] = fmt.Sprint(value)
			}
		}
		result = append(result, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return result
}
