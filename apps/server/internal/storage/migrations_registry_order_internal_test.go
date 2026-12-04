package storage

import "testing"

// TestMigrationRegistryVersionsAreUniqueAndIncreasing catches two branches that chose the same
// migration version, or a version that sorts below one already released. Migrate applies only
// versions above the highest it has recorded, so either would skip a migration on a database that
// already ran the other. It reads the registry in memory, well under a millisecond.
func TestMigrationRegistryVersionsAreUniqueAndIncreasing(t *testing.T) {
	t.Parallel()
	seen := make(map[int64]string, len(migrations))
	for index, item := range migrations {
		if earlier, duplicate := seen[item.version]; duplicate {
			t.Fatalf("migration %d is used by both %q and %q", item.version, earlier, item.name)
		}
		seen[item.version] = item.name
		if index > 0 && item.version <= migrations[index-1].version {
			t.Fatalf("migration %d (%s) is not after %d (%s)", item.version, item.name,
				migrations[index-1].version, migrations[index-1].name)
		}
	}
	// The registry check refuses a repeated version, as two branches landing the same one would.
	repeated := append(append([]migration{}, migrations...), migrations[len(migrations)-1])
	if err := validateMigrationRegistry(repeated); err == nil {
		t.Fatal("the registry check accepted a repeated migration version")
	}
	// Batch 3's migrations follow the processing summary's, in the order they depend on: the
	// portrait galleries go, then the main images are ranked, then studios get their marks.
	for _, pair := range [][2]int64{
		{migrationProcessingSummaryRetries, migrationPerformerPortraitGalleries},
		{migrationPerformerPortraitGalleries, migrationMainImageRanking},
		{migrationMainImageRanking, migrationStudioMarks},
	} {
		if pair[0] >= pair[1] {
			t.Fatalf("migration %d must sort before %d", pair[0], pair[1])
		}
	}
}
