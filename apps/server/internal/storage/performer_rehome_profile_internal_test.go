package storage

import (
	"encoding/json"
	"fmt"
	"slices"
	"testing"
)

// fullProfile gives a record's provider ID the profile a full StashDB or ThePornDB page gives.
func (fixture *splitFixture) fullProfile(entity, namespace, externalID, birthDate, iafd string) {
	fixture.t.Helper()
	fixture.profileClaim(entity, namespace, externalID, "birth_date", birthDate)
	fixture.profileClaim(entity, namespace, externalID, "urls", []map[string]string{{"url": iafd}})
	fixture.profileClaim(entity, namespace, externalID, "country", "US")
	fixture.profileClaim(entity, namespace, externalID, "height_cm", 165)
}

// rehomeProposal is the library's one pending provider ID move card and its stored first move.
func (fixture *splitFixture) rehomeProposal() (PerformerIdentityProposal, PerformerIdentityCorrection) {
	fixture.t.Helper()
	page, err := fixture.database.ListPerformerIdentityProposals(fixture.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || page.Total != 1 || len(page.Items) != 1 || len(page.Items[0].ProviderIDMoves) != 1 {
		fixture.t.Fatalf("provider ID move cards = %+v, %v", page, err)
	}
	candidate, err := fixture.database.GetMetadataMatchCandidate(fixture.ctx, page.Items[0].ProviderID, page.Items[0].ID)
	if err != nil {
		fixture.t.Fatal(err)
	}
	var evidence performerIdentityEvidence
	if err := json.Unmarshal(candidate.EvidenceJSON, &evidence); err != nil || len(evidence.Rehomes) != 1 {
		fixture.t.Fatalf("card evidence = %s, %v", candidate.EvidenceJSON, err)
	}
	return page.Items[0], evidence.Rehomes[0]
}

func hasProfileEvidence(lines []PerformerRehomeProfileEvidence, field, record string, agrees bool) bool {
	return slices.ContainsFunc(lines, func(line PerformerRehomeProfileEvidence) bool {
		return line.Field == field && line.Record == record && line.Agrees == agrees
	})
}

// StashDB holds the same person twice: a full profile (birth date, IAFD page) whose record already
// holds the ThePornDB ID, and a stub its scenes credit. The ID's own profile agrees with the full
// one and the stub has nothing to compare, so the ID stays where it is, whether the scenes alone
// would have moved it automatically or only proposed it. The card stays for the owner, saying
// why: StashDB likely lists the person twice, and the fix is a merge edit there.
func TestARehomeOntoAStashDBStubStaysWithTheFullProfile(t *testing.T) {
	t.Parallel()
	for _, example := range []struct {
		name     string
		disagree bool
	}{
		{name: "scenes alone would move it"},
		{name: "scenes alone would propose it", disagree: true},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, 3, example.disagree, false, false)
			f.fullProfile(f.entity, "stashdb", "left-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
			f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://iafd.com/person.rme/id=corinne-1995/")

			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
				t.Fatalf("the ID left the full profile: %+v, %v", outcome, err)
			}
			item, stored := f.rehomeProposal()
			move := item.ProviderIDMoves[0]
			if stored.Proposal != performerRehomeProfileStays || move.ProfileVerdict != PerformerRehomeProfileStays ||
				move.SourceID != f.entity || move.DestinationID != "right" {
				t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
			}
			for _, field := range []string{"birth_date", "iafd_url"} {
				if !hasProfileEvidence(move.ProfileEvidence, field, PerformerRehomeProfileSource, true) {
					t.Fatalf("card does not list the %s agreeing with the current record: %+v", field, move.ProfileEvidence)
				}
			}
			if slices.ContainsFunc(move.ProfileEvidence, func(line PerformerRehomeProfileEvidence) bool {
				return line.Record == PerformerRehomeProfileDestination
			}) {
				t.Fatalf("the stub has nothing to compare, yet the card lists %+v", move.ProfileEvidence)
			}
			// A later check keeps it where it is.
			if outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil || len(outcome.Rehomed) != 0 {
				t.Fatalf("a second check moved the ID: %+v, %v", outcome, err)
			}
		})
	}
}

// The ID's own profile agrees with the destination's: the proposal stays as the scenes made it,
// and the card lists what agrees.
func TestARehomeProposalListsAgreeingProfileEvidence(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 3, true, false, false)
	f.fullProfile("right", "stashdb", "right-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
	f.fullProfile(f.entity, "theporndb", "moving", "1995-03-05", "https://iafd.com/person.rme/id=corinne-1995")

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("a proposal was applied: %+v, %v", outcome, err)
	}
	item, stored := f.rehomeProposal()
	move := item.ProviderIDMoves[0]
	if stored.Proposal != "scene_evidence_disagrees" || move.ProfileVerdict != PerformerRehomeProfileSupported {
		t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
	}
	for _, field := range []string{"birth_date", "iafd_url", "country", "height_cm"} {
		if !hasProfileEvidence(move.ProfileEvidence, field, PerformerRehomeProfileDestination, true) {
			t.Fatalf("card does not list the %s agreeing with the destination: %+v", field, move.ProfileEvidence)
		}
	}
	// Move ID still applies it, as the owner's choice.
	if err := f.database.DecidePerformerIdentityProposal(f.ctx, defaultLibraryID, item.ID, PerformerProposalMoveID, "operator"); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != "right" {
		t.Fatalf("Move ID left the ID on %s", f.holder("theporndb:moving"))
	}
}

// The destination's birth date differs from the ID's own: scenes that would move it automatically
// only propose it, and the card says why.
func TestAConflictingBirthDateBlocksARehome(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 3, false, false, false)
	f.profileClaim("right", "stashdb", "right-id", "birth_date", "1990-01-01")
	f.profileClaim(f.entity, "theporndb", "moving", "birth_date", "1995-03-04")

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("a move against the birth date was applied: %+v, %v", outcome, err)
	}
	item, stored := f.rehomeProposal()
	move := item.ProviderIDMoves[0]
	if stored.Proposal != performerRehomeProfileConflicts || move.ProfileVerdict != PerformerRehomeProfileBlocked {
		t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
	}
	index := slices.IndexFunc(move.ProfileEvidence, func(line PerformerRehomeProfileEvidence) bool {
		return line.Field == "birth_date" && line.Record == PerformerRehomeProfileDestination && !line.Agrees
	})
	if index < 0 || move.ProfileEvidence[index].Value != "1995-03-04" || move.ProfileEvidence[index].Other != "1990-01-01" {
		t.Fatalf("card does not give the reason: %+v", move.ProfileEvidence)
	}
}

// The current home's IAFD page agrees with the ID's own, its birth date is years off, the stub
// has nothing, and two scenes credit only the stub. The conflict does not cancel the agreement:
// the ID stays where it is, and the card lists both (the conflict moved it).
func TestACurrentHomeThatAgreesAndConflictsKeepsTheID(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 2, false, false, false)
	f.fullProfile(f.entity, "stashdb", "left-id", "1990-01-01", "https://www.iafd.com/person.rme/id=corinne-1995")
	f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://iafd.com/person.rme/id=corinne-1995")

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("the ID was moved automatically: %+v, %v", outcome, err)
	}
	item, stored := f.rehomeProposal()
	move := item.ProviderIDMoves[0]
	if stored.Proposal != performerRehomeProfileStays || move.ProfileVerdict != PerformerRehomeProfileStays {
		t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
	}
	if !hasProfileEvidence(move.ProfileEvidence, "iafd_url", PerformerRehomeProfileSource, true) ||
		!hasProfileEvidence(move.ProfileEvidence, "birth_date", PerformerRehomeProfileSource, false) {
		t.Fatalf("card does not state the agreement and the conflict: %+v", move.ProfileEvidence)
	}
}

// A birth date the current home gives differently, with nothing agreeing anywhere, is a conflict
// too: scenes that would move the ID automatically only propose it, and the card says why.
func TestAConflictWithTheCurrentHomeStopsAnAutomaticRehome(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	rehomeFixture(f, true, 3, false, false, false)
	f.profileClaim(f.entity, "stashdb", "left-id", "birth_date", "1990-01-01")
	f.profileClaim(f.entity, "theporndb", "moving", "birth_date", "1995-03-04")

	outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
	if err != nil || len(outcome.Rehomed) != 0 || f.holder("theporndb:moving") != f.entity {
		t.Fatalf("a move with a profile conflict was applied: %+v, %v", outcome, err)
	}
	item, stored := f.rehomeProposal()
	move := item.ProviderIDMoves[0]
	if stored.Proposal != performerRehomeProfileConflicts || move.ProfileVerdict != PerformerRehomeProfileBlocked ||
		!hasProfileEvidence(move.ProfileEvidence, "birth_date", PerformerRehomeProfileSource, false) {
		t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
	}
}

// IAFD gives one perfid person both genders across the moving ID and the destination: that is a
// conflict, even when a page without its gender matches one of them, so unanimous scenes only
// propose the move and the card says why (the genderless page matched the male
// one, the f/m conflict was dropped, the verdict became supported and the move was applied).
func TestAnIAFDGenderConflictIsNotHiddenByAGenderlessPage(t *testing.T) {
	t.Parallel()
	const (
		female     = "https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm"
		male       = "https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"
		genderless = "https://www.iafd.com/person.rme/perfid=alex"
	)
	for _, example := range []struct {
		name                string
		moving, destination []string
	}{
		{name: "the genderless page on the moving ID", moving: []string{female, genderless}, destination: []string{male}},
		{name: "the genderless page on the destination", moving: []string{female}, destination: []string{male, genderless}},
		{name: "both genders on the moving ID", moving: []string{female, male}, destination: []string{genderless}},
		{name: "both genders on the destination", moving: []string{genderless}, destination: []string{female, male}},
	} {
		t.Run(example.name, func(t *testing.T) {
			links := func(urls []string) []map[string]string {
				var list []map[string]string
				for _, link := range urls {
					list = append(list, map[string]string{"url": link})
				}
				return list
			}
			f := newSplitFixture(t)
			rehomeFixture(f, true, 3, false, false, false)
			f.profileClaim(f.entity, "theporndb", "moving", "urls", links(example.moving))
			f.profileClaim("right", "stashdb", "right-id", "urls", links(example.destination))

			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.Rehomed) != 0 || len(outcome.Merged) != 0 || f.holder("theporndb:moving") != f.entity {
				t.Fatalf("a move against an IAFD gender conflict was applied: %+v, %v", outcome, err)
			}
			item, stored := f.rehomeProposal()
			move := item.ProviderIDMoves[0]
			if stored.Proposal != performerRehomeProfileConflicts || move.ProfileVerdict != PerformerRehomeProfileBlocked ||
				!hasProfileEvidence(move.ProfileEvidence, "iafd_url", PerformerRehomeProfileDestination, false) ||
				hasProfileEvidence(move.ProfileEvidence, "iafd_url", PerformerRehomeProfileDestination, true) {
				t.Fatalf("card = %+v, stored proposal %q", move, stored.Proposal)
			}
		})
	}
}

// A homepage, a bare social host or a studio page the stub shares with the ID is no agreement: the
// ID still stays with the full profile it matches, and with no profile to match, the stub gets no
// supported verdict from them (any identical URL counted as strong).
func TestASharedHomepageOrStudioPageDoesNotSupportARehome(t *testing.T) {
	t.Parallel()
	shared := []map[string]string{{"url": "https://www.iafd.com/"}, {"url": "https://twitter.com"},
		{"url": "https://www.iafd.com/studio.rme/studio=8302/brambles.htm"}, {"url": "https://theporndb.net/sites/brambles"}}
	for _, example := range []struct {
		name     string
		fullHome bool
		verdict  string
	}{
		{name: "the current home matches", fullHome: true, verdict: PerformerRehomeProfileStays},
		{name: "nothing else matches", verdict: ""},
	} {
		t.Run(example.name, func(t *testing.T) {
			f := newSplitFixture(t)
			rehomeFixture(f, true, 3, true, false, false)
			links := append([]map[string]string{{"url": "https://www.iafd.com/person.rme/id=corinne-1995"}}, shared...)
			f.profileClaim(f.entity, "theporndb", "moving", "urls", links)
			f.profileClaim(f.entity, "theporndb", "moving", "birth_date", "1995-03-04")
			if example.fullHome {
				f.fullProfile(f.entity, "stashdb", "left-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
			}
			f.profileClaim("right", "stashdb", "right-id", "urls", shared)

			outcome, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true)
			if err != nil || len(outcome.Rehomed) != 0 || f.holder("theporndb:moving") != f.entity {
				t.Fatalf("the ID moved: %+v, %v", outcome, err)
			}
			item, _ := f.rehomeProposal()
			move := item.ProviderIDMoves[0]
			if move.ProfileVerdict != example.verdict || slices.ContainsFunc(move.ProfileEvidence,
				func(line PerformerRehomeProfileEvidence) bool {
					return line.Record == PerformerRehomeProfileDestination
				}) {
				t.Fatalf("card = %+v", move)
			}
		})
	}
}

// A name, an alias, and a profile that agrees are never a move on their own: with no scene
// crediting the ID, nothing is proposed.
func TestANameAndProfileAloneProposeNoRehome(t *testing.T) {
	t.Parallel()
	f := newSplitFixture(t)
	f.providerID("theporndb", "moving", "")
	f.performer("right", "Corinne", "stashdb", "right-id")
	f.profileClaim("right", "stashdb", "right-id", "aliases", []string{"Corinne"})
	f.fullProfile("right", "stashdb", "right-id", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")
	f.fullProfile(f.entity, "theporndb", "moving", "1995-03-04", "https://www.iafd.com/person.rme/id=corinne-1995")

	if _, err := f.database.ReconcilePerformerIdentity(f.ctx, f.entity, true); err != nil {
		t.Fatal(err)
	}
	if f.holder("theporndb:moving") != f.entity {
		t.Fatalf("the ID moved on its name and profile alone")
	}
	page, err := f.database.ListPerformerIdentityProposals(f.ctx, PerformerProposalParams{
		LibraryID: defaultLibraryID, Reason: PerformerProposalReasonRehome, Limit: 10})
	if err != nil || page.Total != 0 {
		t.Fatalf("a provider ID move was proposed on a name: %+v, %v", page, err)
	}
}

// profileFacts reads test profiles, each an ID's field -> encoded value map.
func profileFacts(profiles ...map[string]string) []rehomeProfileFacts {
	facts := make([]rehomeProfileFacts, 0, len(profiles))
	for _, profile := range profiles {
		facts = append(facts, rehomeProfileFactsOf(profile))
	}
	return facts
}

func TestRehomeProfileEvidenceComparesOnlyProfileFacts(t *testing.T) {
	t.Parallel()
	corinne := map[string]string{"name": `"Corinne"`, "aliases": `["Corinne"]`, "birth_date": `"1995-03-04"`,
		"urls": `["https://www.iafd.com/person.rme/id=a","https://twitter.com/corinne"]`, "gender": `"FEMALE"`}
	for _, example := range []struct {
		name   string
		moving map[string]string // corinne when nil
		record []map[string]string
		want   []PerformerRehomeProfileEvidence
		strong bool
		block  bool
	}{
		{name: "names never count", record: []map[string]string{{"name": `"Corinne"`, "aliases": `["Corinne"]`}}},
		{name: "a day apart agrees", record: []map[string]string{{"birth_date": `"1995-03-05"`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Agrees: true, Value: "1995-03-04", Other: "1995-03-05"}}},
		{name: "two days apart conflicts", record: []map[string]string{{"birth_date": `"1995-03-06"`}}, block: true,
			want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Value: "1995-03-04", Other: "1995-03-06"}}},
		{name: "a datetime is read as its date", record: []map[string]string{{"birth_date": `"1995-03-04T00:00:00Z"`}},
			strong: true, want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Agrees: true, Value: "1995-03-04",
				Other: "1995-03-04"}}},
		{name: "the same year agrees weakly", record: []map[string]string{{"birth_date": `"1995"`}},
			want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Agrees: true, Value: "1995-03-04", Other: "1995"}}},
		{name: "a year and month compare by year", record: []map[string]string{{"birth_date": `"1995-11"`}},
			want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Agrees: true, Value: "1995-03-04", Other: "1995"}}},
		{name: "another year conflicts", record: []map[string]string{{"birth_date": `"1994"`}}, block: true,
			want: []PerformerRehomeProfileEvidence{{Field: "birth_date", Value: "1995-03-04", Other: "1994"}}},
		{name: "two years only agree weakly", moving: map[string]string{"birth_date": `"1995"`},
			record: []map[string]string{{"birth_date": `"1995"`}},
			want:   []PerformerRehomeProfileEvidence{{Field: "birth_date", Agrees: true, Value: "1995", Other: "1995"}}},
		{name: "another IAFD page conflicts", record: []map[string]string{{"urls": `[{"url":"https://iafd.com/person.rme/id=b"}]`}},
			block: true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Value: "iafd.com/person.rme/id=a",
				Other: "iafd.com/person.rme/id=b"}}},
		{name: "an IAFD page agrees whatever its query", record: []map[string]string{{"urls": `["https://iafd.com/person.rme/id=A?tab=films"]`}},
			strong: true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Agrees: true, Value: "iafd.com/person.rme/id=a",
				Other: "iafd.com/person.rme/id=A?tab=films"}}},
		{name: "a perfid page without its gender agrees with one that gives it",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=corinne"]`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Agrees: true,
				Value: "iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm", Other: "iafd.com/person.rme/perfid=corinne"}}},
		{name: "the oldest perfid page agrees with the newer one",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm"]`},
			record: []map[string]string{{"urls": `["http://www.iafd.com/person.asp?perfid=Corinne&gender=f"]`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Agrees: true,
				Value: "iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm", Other: "iafd.com/person.asp?perfid=Corinne&gender=f"}}},
		{name: "a perfid page of the other gender conflicts",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=corinne/gender=m/corinne.htm"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=corinne/gender=f/corinne.htm", Other: "iafd.com/person.rme/perfid=corinne/gender=m/corinne.htm"}}},
		// A perfid page without its gender agrees only while neither side also gives the other
		// gender for that person: both genders across the two IDs are a conflict (
		// a genderless page matched the male one and hid the female one's conflict).
		{name: "a genderless perfid page does not hide the moving ID's other gender",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm","https://www.iafd.com/person.rme/perfid=alex"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm", Other: "iafd.com/person.rme/perfid=alex/gender=m/alex.htm"}}},
		{name: "a genderless perfid page does not hide the record's other gender",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm","https://www.iafd.com/person.rme/perfid=alex"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm", Other: "iafd.com/person.rme/perfid=alex/gender=m/alex.htm"}}},
		{name: "both genders on the moving ID conflict with a genderless page",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm","https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm", Other: "iafd.com/person.rme/perfid=alex"}}},
		{name: "both genders on the record conflict with a genderless page",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm","https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex", Other: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm"}}},
		// The two genders split across two of the record's IDs are a conflict too: genders are
		// counted across the whole record, not one ID at a time.
		{name: "genders split across two of the record's IDs conflict with a genderless page",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm"]`},
				{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`}},
			block: true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex", Other: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm"}}},
		{name: "a gendered moving page does not agree past the record's other gender on another ID",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex"]`},
				{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`}},
			block: true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm", Other: "iafd.com/person.rme/perfid=alex"}}},
		{name: "a gender conflict on one perfid is not hidden by another that agrees",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=f/alex.htm","https://www.iafd.com/person.rme/perfid=sam/gender=f/sam.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm","https://www.iafd.com/person.rme/perfid=sam/gender=f/sam.htm"]`}},
			strong: true, block: true, want: []PerformerRehomeProfileEvidence{
				{Field: "iafd_url", Agrees: true, Value: "iafd.com/person.rme/perfid=sam/gender=f/sam.htm",
					Other: "iafd.com/person.rme/perfid=sam/gender=f/sam.htm"},
				{Field: "iafd_url", Value: "iafd.com/person.rme/perfid=alex/gender=f/alex.htm",
					Other: "iafd.com/person.rme/perfid=alex/gender=m/alex.htm"}}},
		// One link naming both forms is read as both, so its perfid still conflicts with another
		// ID's.
		{name: "a link with both an id and a perfid keeps the perfid's conflict",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/id=a/perfid=alex/gender=f/alex.htm"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=alex/gender=m/alex.htm"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/id=a/perfid=alex/gender=f/alex.htm", Other: "iafd.com/person.rme/perfid=alex/gender=m/alex.htm"}}},
		{name: "a percent-escaped IAFD page is read unescaped",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/id%3Dalice"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/id=bob"]`}},
			block:  true, want: []PerformerRehomeProfileEvidence{{Field: "iafd_url",
				Value: "iafd.com/person.rme/id%3Dalice", Other: "iafd.com/person.rme/id=bob"}}},
		{name: "a percent-escaped IAFD page agrees with the same page unescaped",
			moving: map[string]string{"urls": `["https://www.iafd.com/person.rme/id%3Dalice"]`},
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/id=alice"]`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Agrees: true,
				Value: "iafd.com/person.rme/id%3Dalice", Other: "iafd.com/person.rme/id=alice"}}},
		{name: "an id page and a perfid page are neither",
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=someone/gender=f/someone.htm"]`}}},
		{name: "an id page and a perfid page do not hide an id match on another ID",
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/perfid=someone/gender=f/someone.htm"]`},
				{"urls": `["https://www.iafd.com/person.rme/id=a"]`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "iafd_url", Agrees: true, Value: "iafd.com/person.rme/id=a",
				Other: "iafd.com/person.rme/id=a"}}},
		{name: "an IAFD page one ID agrees with does not hide another ID's conflict",
			record: []map[string]string{{"urls": `["https://www.iafd.com/person.rme/id=a"]`},
				{"urls": `["https://www.iafd.com/person.rme/id=b"]`}}, strong: true, block: true,
			want: []PerformerRehomeProfileEvidence{
				{Field: "iafd_url", Agrees: true, Value: "iafd.com/person.rme/id=a", Other: "iafd.com/person.rme/id=a"},
				{Field: "iafd_url", Value: "iafd.com/person.rme/id=a", Other: "iafd.com/person.rme/id=b"}}},
		{name: "a birth date one ID agrees with does not hide another ID's conflict",
			record: []map[string]string{{"birth_date": `"1980-01-01"`}, {"birth_date": `"1995-03-04"`}}, strong: true, block: true,
			want: []PerformerRehomeProfileEvidence{
				{Field: "birth_date", Agrees: true, Value: "1995-03-04", Other: "1995-03-04"},
				{Field: "birth_date", Value: "1995-03-04", Other: "1980-01-01"}}},
		{name: "a social account is listed, never strong", record: []map[string]string{{"urls": `["https://twitter.com/Corinne/"]`}},
			want: []PerformerRehomeProfileEvidence{{Field: "profile_url", Agrees: true, Value: "twitter.com/corinne",
				Other: "twitter.com/corinne"}}},
		{name: "a shared page of one person agrees",
			moving: map[string]string{"urls": `["https://www.babepedia.com/babe/Corinne"]`},
			record: []map[string]string{{"urls": `["https://babepedia.com/babe/Corinne/"]`}}, strong: true,
			want: []PerformerRehomeProfileEvidence{{Field: "profile_url", Agrees: true, Value: "babepedia.com/babe/corinne",
				Other: "babepedia.com/babe/corinne"}}},
		{name: "a ThePornDB page by slug is listed, never strong",
			moving: map[string]string{"urls": `["https://theporndb.net/performers/corinne"]`},
			record: []map[string]string{{"urls": `["https://theporndb.net/performers/corinne"]`}},
			want: []PerformerRehomeProfileEvidence{{Field: "profile_url", Agrees: true, Value: "theporndb.net/performers/corinne",
				Other: "theporndb.net/performers/corinne"}}},
		{name: "a stash-box page by ID agrees",
			moving: map[string]string{"urls": `["https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001"]`},
			record: []map[string]string{{"urls": `["https://stashdb.org/performers/7d58546c-0000-4000-8000-000000000001/"]`}},
			strong: true, want: []PerformerRehomeProfileEvidence{{Field: "profile_url", Agrees: true,
				Value: "stashdb.org/performers/7d58546c-0000-4000-8000-000000000001",
				Other: "stashdb.org/performers/7d58546c-0000-4000-8000-000000000001"}}},
		{name: "a stash-box search page counts for nothing",
			moving: map[string]string{"urls": `["https://stashdb.org/performers/search","https://fansdb.cc/performers/search","https://theporndb.net/performers/search"]`},
			record: []map[string]string{{"urls": `["https://stashdb.org/performers/search","https://fansdb.cc/performers/search","https://theporndb.net/performers/search"]`}}},
		{name: "a site's homepage or a bare host counts for nothing",
			moving: map[string]string{"urls": `["https://www.iafd.com/","https://twitter.com","https://onlyfans.com/","https://instagram.com"]`},
			record: []map[string]string{{"urls": `["https://iafd.com","https://twitter.com/","https://onlyfans.com","https://www.instagram.com/"]`}}},
		{name: "a studio, distributor or network page counts for nothing",
			moving: map[string]string{"urls": `["https://www.iafd.com/studio.rme/studio=123/brambles.htm","https://www.iafd.com/distrib.rme/distrib=9/x.htm","https://theporndb.net/sites/brambles","https://stashdb.org/studios/abc"]`},
			record: []map[string]string{{"urls": `["https://iafd.com/studio.rme/studio=123/brambles.htm","https://iafd.com/distrib.rme/distrib=9/x.htm","https://theporndb.net/sites/brambles","https://stashdb.org/studios/abc"]`}}},
		{name: "a gender alone is not strong", record: []map[string]string{{"gender": `"female"`}},
			want: []PerformerRehomeProfileEvidence{{Field: "gender", Agrees: true, Value: "FEMALE", Other: "FEMALE"}}},
	} {
		t.Run(example.name, func(t *testing.T) {
			moving := example.moving
			if moving == nil {
				moving = corinne
			}
			lines, strong, block := compareRehomeProfile(rehomeProfileFactsOf(moving), profileFacts(example.record...), "")
			if strong != example.strong || block != example.block || !slices.Equal(lines, example.want) {
				t.Fatalf("compare = %+v strong %v block %v, want %+v strong %v block %v", lines, strong, block,
					example.want, example.strong, example.block)
			}
		})
	}
}

// Profile evidence only makes a move stricter. Every one of the 16 combinations of the four
// flags is generated: any conflict ends in stays or blocked, which never apply automatically
// (planPerformerRehomeTx turns both into a proposal); only strong agreement with the current home
// and nothing on the destination stays; and supported, which leaves the scenes to decide, needs
// strong agreement with the destination and no conflict anywhere.
func TestRehomeProfileDecisionNeverIgnoresAConflict(t *testing.T) {
	t.Parallel()
	for combination := range 16 {
		sourceStrong, sourceBlock := combination&1 != 0, combination&2 != 0
		destinationStrong, destinationBlock := combination&4 != 0, combination&8 != 0
		got := rehomeProfileDecision(sourceStrong, sourceBlock, destinationStrong, destinationBlock)
		name := fmt.Sprintf("source strong %v block %v, destination strong %v block %v", sourceStrong, sourceBlock,
			destinationStrong, destinationBlock)
		var want string
		switch {
		case sourceStrong && !destinationStrong && !destinationBlock:
			want = PerformerRehomeProfileStays
		case sourceBlock || destinationBlock:
			want = PerformerRehomeProfileBlocked
		case destinationStrong:
			want = PerformerRehomeProfileSupported
		}
		if got != want {
			t.Errorf("%s: decision %q, want %q", name, got, want)
		}
		if mayApply := got == "" || got == PerformerRehomeProfileSupported; mayApply && (sourceBlock || destinationBlock) {
			t.Errorf("%s: a conflict leaves %q, which the scenes may apply automatically", name, got)
		}
		if got == PerformerRehomeProfileSupported && !destinationStrong {
			t.Errorf("%s: supported without strong agreement on the destination", name)
		}
	}
}
