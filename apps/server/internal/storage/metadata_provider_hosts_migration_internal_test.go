package storage

import (
	"context"
	"strings"
	"testing"
	"time"
)

func TestExistingPresetConnectionsAreApprovedAndCustomEndpointsWait(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	config := Config{DSN: testDSN(t)}
	database, err := Open(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	library, err := database.CreateLibrary(ctx, CreateLibraryParams{Name: "Upgrade"})
	if err != nil {
		t.Fatal(err)
	}
	accepted := time.Now().UTC()
	rows := map[string]CreateMetadataProviderParams{
		"stashdb": {Key: "stashdb", Adapter: MetadataProviderAdapterStashBox, Endpoint: "https://stashdb.org/graphql",
			ImageHosts: []string{"stashdb.org", "images.stashdb.org", "elsewhere.example.org"}},
		"tmdb": {Key: "tmdb", Adapter: MetadataProviderAdapterTMDB, Endpoint: "https://api.themoviedb.org/3",
			ImageHosts: []string{"image.tmdb.org"}, ContentProfile: MetadataContentProfileGeneral, TermsAcceptedAt: &accepted},
		"fansdb": {Key: "fansdb", Adapter: MetadataProviderAdapterStashBox, Endpoint: "https://mirror.example.org/graphql",
			ImageHosts: []string{"images.fansdb.cc"}},
		"custom": {Key: "custom", Adapter: MetadataProviderAdapterStashBox, Endpoint: "https://box.example.org/graphql"},
	}
	ids := map[string]string{}
	for key, params := range rows {
		params.LibraryID, params.Name, params.Version = library.ID, key, "1"
		params.AllowedFields = []string{"external_alias"}
		provider, err := database.CreateMetadataProvider(ctx, params)
		if err != nil {
			t.Fatalf("create %s: %v", key, err)
		}
		ids[key] = provider.ID
	}
	removeCatalogEventAncestryForUpgrade(t, database)
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM schema_migrations WHERE version>=?`), migrationProviderHostApprovals); err != nil {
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
	want := map[string]string{
		"stashdb": "stashdb.org|images.stashdb.org,stashdb.org",
		"tmdb":    "api.themoviedb.org|image.tmdb.org",
		"fansdb":  "|",
		"custom":  "|",
	}
	for key, expected := range want {
		provider, err := database.GetMetadataProvider(ctx, ids[key])
		if err != nil {
			t.Fatal(err)
		}
		endpoint, images := provider.ApprovedProviderHosts()
		if got := endpoint + "|" + strings.Join(images, ","); got != expected {
			t.Fatalf("%s approvals after upgrade = %q, want %q (%#v)", key, got, expected, provider.HostApprovals)
		}
	}
}
