package storage_test

import (
	"slices"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// Claims-table indexes beyond the original entity lookup require a reviewed
// concurrent build. The gender observation index serves expiry sweeps.
func TestClaimsTableIndexes(t *testing.T) {
	t.Parallel()
	forEachCharacterizationDatabase(t, "claims-indexes", func(t *testing.T, database *storage.Database) {
		indexes, err := storage.TableIndexNamesForTest(database, "relational_metadata_claims")
		if err != nil {
			t.Fatal(err)
		}
		want := []string{"relational_metadata_claims_entity_field_idx", "relational_metadata_claims_gender_observed_idx"}
		if !slices.Equal(indexes, want) {
			t.Fatalf("relational_metadata_claims indexes = %v, want %v", indexes, want)
		}
	})
}
