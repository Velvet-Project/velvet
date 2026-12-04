package storage

import "testing"

// A provider's own word joins its IDs through any ID the record does not hold:
// with A and C held and redirects A to B and B to C, A and C are one StashDB person. Unrelated IDs
// stay apart, and a scene's evidence ID joins nothing.
func TestProviderIDsGroupThroughUnheldIntermediates(t *testing.T) {
	t.Parallel()
	held := []heldProviderID{{"stashdb", "a"}, {"stash-box:stashdb.org:performer", "c"}, {"stashdb", "d"}, {"theporndb", "t1"}}
	groups := groupProviderIDs(held, []storedProviderRedirect{
		{namespace: "stashdb", from: "a", to: "b"}, {namespace: "stashdb", from: "b", to: "c"}})
	if people := groups["stashdb"]; len(people) != 2 || len(people[0]) != 2 || people[1][0].externalID != "d" {
		t.Fatalf("StashDB people %+v, want a and c together, d apart", people)
	}
	if conflict, found := performerProviderConflict(held, nil); !found || len(conflict.IDs) != 3 {
		t.Fatalf("without the redirects: %+v %v", conflict, found)
	}
	if _, found := performerProviderConflict(held[:2], []storedProviderRedirect{
		{namespace: "stashdb", from: "a", to: "b"}, {namespace: "stashdb", from: "b", to: "c"}}); found {
		t.Fatal("a chain through an unheld ID conflicts")
	}
	scene := fetchListingJoins("stashdb", []ProviderMetadataClaim{
		{ValueJSON: []byte(`{"namespace":"stashdb","externalId":"a"}`), EvidenceJSON: []byte(`{"sourceEvidence":{"externalId":"scene-1"}}`)},
		{ValueJSON: []byte(`{"namespace":"stashdb","externalId":"d"}`), EvidenceJSON: []byte(`{"sourceEvidence":{"externalId":"scene-1"}}`)}})
	if len(scene) != 0 {
		t.Fatalf("a scene's evidence joined %+v", scene)
	}
}

// One fetch's claims carry evidence that differs in details (production: StashDB's plugin wraps
// some in sourceEvidence, some not); they are one listing when they name one fetched ID.
func TestOneFetchsListingJoinsAcrossDifferingEvidence(t *testing.T) {
	t.Parallel()
	joins := fetchListingJoins("stashdb", []ProviderMetadataClaim{
		{ValueJSON: []byte(`{"namespace":"stashdb","externalId":"merged"}`),
			EvidenceJSON: []byte(`{"plugin":{"id":"stashbox"},"sourceEvidence":{"externalId":"live","deleted":false}}`)},
		{ValueJSON: []byte(`{"namespace":"stashdb","externalId":"live"}`),
			EvidenceJSON: []byte(`{"externalId":"live","adapter":"stash_box","candidateCount":1}`)},
	})
	if len(joins) != 1 || joins[0].from != "merged" || joins[0].to != "live" {
		t.Fatalf("joins %+v, want merged joined to live", joins)
	}
}
