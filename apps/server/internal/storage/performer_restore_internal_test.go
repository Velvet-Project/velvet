package storage

import (
	"errors"
	"testing"
)

// A portable restore never brings back a performer holding two StashDB people: the
// combination is reported as a restore conflict and nothing is applied. Two StashDB IDs StashDB's
// own record lists together restore as one person.
func TestARestoreRefusesTwoStashDBPeopleOnOnePerformer(t *testing.T) {
	t.Parallel()
	for _, item := range []struct {
		name    string
		listing bool
	}{{"unrelated StashDB IDs", false}, {"IDs StashDB's record lists together", true}} {
		t.Run(item.name, func(t *testing.T) {
			fixture := newConcurrencyFixture(t)
			fixture.performer("p-two", "Two", "stashdb:s1", "stashdb:s2")
			if item.listing {
				at := fixture.now()
				for _, id := range []string{"s1", "s2"} {
					fixture.sql(`INSERT INTO relational_metadata_claims (id,entity_id,field_name,value_json,provider,provider_version,
						evidence_json,confidence,authority,observed_at,created_at) VALUES (?,'p-two','external_alias',?,'stashdb','1',
						'{"externalId":"s1"}',1,100,?,?)`, "listing-"+id, `{"namespace":"stashdb","externalId":"`+id+`"}`, at, at)
				}
			}
			snapshot, err := fixture.database.ExportPortableCatalog(fixture.ctx, defaultLibraryID)
			if err != nil {
				t.Fatal(err)
			}
			target, err := Open(fixture.ctx, upgradeTestConfig(t))
			if err != nil {
				t.Fatal(err)
			}
			defer target.Close()
			result, err := target.ImportPortableCatalog(fixture.ctx, defaultLibraryID, snapshot, PortableCatalogImportOptions{})
			if item.listing {
				if err != nil || !result.Applied {
					t.Fatalf("a listed pair did not restore: %+v %v", result, err)
				}
				return
			}
			if !errors.Is(err, ErrPortableCatalogConflict) || result.Applied || len(result.Conflicts) != 1 ||
				result.Conflicts[0].ID != "p-two" {
				t.Fatalf("restore of two StashDB people: %+v %v", result, err)
			}
		})
	}
}
