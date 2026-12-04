package storage

import (
	"context"
	"encoding/json"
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
