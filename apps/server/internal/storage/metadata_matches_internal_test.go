package storage

import (
	"strings"
	"testing"
)

func TestMetadataAliasInsertDoesNotAbortTransactionOnExistingAlias(t *testing.T) {
	t.Parallel()
	statement := metadataAliasInsertStatement("catalog_entity_aliases",
		"library_id,namespace,external_id,entity_id,created_at")
	if !strings.Contains(statement, "ON CONFLICT DO NOTHING") {
		t.Fatalf("alias insert must remain usable after an existing alias: %q", statement)
	}
}
