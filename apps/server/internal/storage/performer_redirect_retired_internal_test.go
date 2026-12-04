package storage

import (
	"testing"
	"time"
)

// A record holding only a merged StashDB ID, whose stored claims say StashDB redirected it, is the
// production shape the retired-ID migration leaves unmarked (it marks records holding two IDs of
// one provider). Following the redirect attaches the surviving ID, which no one holds, and marks
// the merged one retired into it in the same transaction (the mark once waited for the
// next refresh, so the record showed two current StashDB IDs, one with no details).
func TestFollowingARedirectToAnUnheldIDRetiresTheMergedOne(t *testing.T) {
	t.Parallel()
	fixture := newSplitFixture(t)
	fixture.performer("p-halden", "Hollis Halden", "stashdb", "7538f679-old",
		`{"deleted":true,"externalId":"7538f679-old","mergedIntoId":"10d31d44-new"}`)
	if _, _, err := fixture.database.reconcilePerformerIdentity(fixture.ctx, nil, "p-halden", time.Now().UTC(), performerIdentityLockWait); err != nil {
		t.Fatal(err)
	}
	rows, err := fixture.database.sql.QueryContext(fixture.ctx, `SELECT external_id, retired_into FROM catalog_entity_aliases
		WHERE entity_id = 'p-halden' ORDER BY external_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	retired := map[string]string{}
	for rows.Next() {
		var id, into string
		if err := rows.Scan(&id, &into); err != nil {
			t.Fatal(err)
		}
		retired[id] = into
	}
	if len(retired) != 2 || retired["7538f679-old"] != "10d31d44-new" || retired["10d31d44-new"] != "" {
		t.Fatalf("retired %v; want the merged ID retired into the surviving one it was redirected to", retired)
	}
}
