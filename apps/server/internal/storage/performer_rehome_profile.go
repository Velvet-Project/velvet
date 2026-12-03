package storage

import (
	"maps"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Profile evidence on a provider ID move. The scenes say where an ID's credits
// point; the profile the ID's own provider gives says who it is. Before a move is planned, that
// profile is compared with the profile of each of the record's other IDs (the current home) and
// of each of the destination's IDs, field by field, by what each provider's own fetch gave.
//
// Profile evidence only ever makes a move stricter: it can stop an automatic move and explain a
// card, never apply a move the scenes alone would not. When in doubt, nothing moves on its own.
//   - Strong agreement: a full birth date within a day, the same IAFD person, or the same page of
//     one person on a site Core knows (performerPageOf). A year-only birth date, a social account
//     (which a couple or a studio may share), a ThePornDB page by slug rather than ID, a country,
//     height, gender or eye color is listed and decides nothing.
//   - A conflict: a birth date more than a day (or a year) apart, or IAFD person pages of the same
//     form that name different people, from any one ID of a record, even when another of its IDs
//     agrees. A perfid person the moving ID and the compared ID give both genders is a conflict
//     even when a page that leaves out its gender matches one of them.
//   - stays: the current home has strong agreement and the destination has neither strong
//     agreement nor a conflict (a stub), even when the current home also conflicts on another
//     field. The ID is not moved and the card says why: the provider likely lists the person
//     twice, and the fix is a merge on that provider.
//   - blocked: any other conflict, on either record. The move is never applied automatically and
//     the card states the conflict; Move ID stays the owner's choice.
//   - supported: the destination has strong agreement and nothing conflicts. The scenes decide.
//
// A name or alias is never compared, so it is never evidence. This changes only where a
// non-StashDB ID is proposed to go; two StashDB IDs never join here.

// Profile verdicts of a provider ID move.
const (
	PerformerRehomeProfileSupported = "supported"
	PerformerRehomeProfileBlocked   = "blocked"
	PerformerRehomeProfileStays     = "stays"
)

// The records a profile evidence line compares the moving ID with.
const (
	PerformerRehomeProfileSource      = "source"
	PerformerRehomeProfileDestination = "destination"
)

// The proposals a profile verdict gives a move.
const (
	performerRehomeProfileConflicts = "profile_conflicts"
	performerRehomeProfileStays     = "profile_agrees_with_current_home"
)

// rehomeProfileHeightTolerance is how many centimeters two providers' heights may differ and agree.
const rehomeProfileHeightTolerance = 2

// PerformerRehomeProfileEvidence is one compared field: the moving ID's own value, and the
// compared record's (the matching one when it agrees).
type PerformerRehomeProfileEvidence struct {
	// Field is birth_date, iafd_url, profile_url, country, height_cm, gender or eye_color.
	Field string `json:"field"`
	// Record is source (the ID's current record) or destination.
	Record string `json:"record"`
	Agrees bool   `json:"agrees"`
	Value  string `json:"value"`
	Other  string `json:"other"`
}

// The claim fields a move compares.
var rehomeProfileFields = []string{"birth_date", "urls", "country", "height_cm", "gender", "eye_color"}

// rehomeBirthDate is a birth date as precise as the provider gave it: a full date (a datetime's
// leading YYYY-MM-DD), or only its year.
type rehomeBirthDate struct {
	text string // YYYY-MM-DD, or YYYY when only the year is known
	year int
	full bool
}

// rehomeBirthDateOf reads a birth date claim: YYYY-MM-DD, a datetime starting with one, YYYY or
// YYYY-MM (compared by year).
func rehomeBirthDateOf(value string) (rehomeBirthDate, bool) {
	value = strings.TrimSpace(value)
	if len(value) >= len(time.DateOnly) {
		date := value[:len(time.DateOnly)]
		rest := value[len(time.DateOnly):]
		if parsed, err := time.Parse(time.DateOnly, date); err == nil && (rest == "" || rest[0] == 'T' || rest[0] == ' ') {
			return rehomeBirthDate{text: date, year: parsed.Year(), full: true}, true
		}
	}
	year := value
	if len(value) == len("2006-01") && value[4] == '-' {
		if month, err := strconv.Atoi(value[5:]); err != nil || month < 1 || month > 12 {
			return rehomeBirthDate{}, false
		}
		year = value[:4]
	}
	if len(year) != 4 || !digitsOnly(year) {
		return rehomeBirthDate{}, false
	}
	number, _ := strconv.Atoi(year)
	return rehomeBirthDate{text: year, year: number}, number > 0
}

// compareRehomeBirthDates reports whether two birth dates agree, and whether that is strong: two
// full dates agree within a day (birthDatesDiffer, UTC dates), anything less precise by year,
// which is never strong.
func compareRehomeBirthDates(first, second rehomeBirthDate) (agrees, strong bool) {
	if first.full && second.full {
		agrees = !birthDatesDiffer(first.text, second.text)
		return agrees, agrees
	}
	return first.year == second.year, false
}

// rehomeIAFDPage is an IAFD person page, by the form it was written in: id=<id>, or
// perfid=<slug> with its gender ("" when the link leaves it out). url is the normalized link.
type rehomeIAFDPage struct{ kind, key, gender, url string }

// rehomeProfileFacts are the comparable values of one provider ID's profile.
type rehomeProfileFacts struct {
	birth                rehomeBirthDate
	hasBirth             bool
	country, gender, eye string
	height               int
	iafd                 []rehomeIAFDPage
	// One person's pages on sites Core knows, and those listed but never strong (social accounts,
	// ThePornDB slug pages).
	pages, accounts []string
}

// rehomeProfileFactsOf reads the facts of a profile given as a field -> encoded value map.
func rehomeProfileFactsOf(fields map[string]string) rehomeProfileFacts {
	facts := rehomeProfileFacts{
		country: strings.ToUpper(proposalFieldText(fields["country"])),
		gender:  strings.ToUpper(proposalFieldText(fields["gender"])),
		eye:     strings.ToLower(proposalFieldText(fields["eye_color"])),
		height:  max(proposalFieldInt(fields["height_cm"]), 0),
	}
	facts.birth, facts.hasBirth = rehomeBirthDateOf(proposalFieldText(fields["birth_date"]))
	for _, link := range decodeProfileURLs(fields["urls"]) {
		normalized := normalizeProfileURL(link)
		if normalized == "" || rehomeSharedPage(normalized) {
			continue
		}
		if pages := rehomeIAFDPagesOf(normalized); len(pages) > 0 {
			for _, page := range pages {
				if !slices.Contains(facts.iafd, page) {
					facts.iafd = append(facts.iafd, page)
				}
			}
			continue
		}
		page, _ := performerPageOf(normalized, nil)
		if !page {
			continue
		}
		key := rehomePageKey(normalized)
		host, _, _ := strings.Cut(key, "/")
		list := &facts.pages
		if rehomeSocialSite(host) || rehomeSlugPage(host, normalized) {
			list = &facts.accounts
		}
		if !slices.Contains(*list, key) {
			*list = append(*list, key)
		}
	}
	return facts
}

// rehomePageKey is a normalized link compared case-insensitively: handles and slugs are not
// case-sensitive on the sites Core knows a person's page on.
func rehomePageKey(normalized string) string {
	return strings.ToLower(normalized)
}

// rehomeSharedPageShapes are page shapes that many performers share and that never count, even
// should a site's person-page shape in performerPageSites widen: IAFD's studio, distributor,
// title and list pages, and the stash-box providers' studio, scene and list pages. A homepage or
// any page with no path counts for nothing either (rehomeSharedPage).
var rehomeSharedPageShapes = map[string][]string{
	"iafd.com":      {"studio.rme", "distrib.rme", "title.rme", "lookuptitle.rme", "lookupstudio.rme", "results.asp", "ramesearch.asp", "news.asp", "year.rme"},
	"stashdb.org":   {"studios", "scenes", "tags", "search", "edits", "users"},
	"fansdb.cc":     {"studios", "scenes", "tags", "search", "edits", "users"},
	"theporndb.net": {"sites", "networks", "scenes", "movies", "jav", "search", "tags"},
}

// rehomeSharedPage reports whether a normalized link is a page many performers share: a site
// root, a known shared shape (rehomeSharedPageShapes), or a list (a path ending in a query of a
// search or page).
func rehomeSharedPage(normalized string) bool {
	host, rest, _ := strings.Cut(normalized, "/")
	path, _, _ := strings.Cut(rest, "?")
	first, _, _ := strings.Cut(strings.Trim(path, "/"), "/")
	if first == "" {
		return true
	}
	for site, shapes := range rehomeSharedPageShapes {
		if host != site && !strings.HasSuffix(host, "."+site) {
			continue
		}
		return slices.ContainsFunc(shapes, func(shape string) bool { return strings.EqualFold(first, shape) })
	}
	return false
}

// rehomeSocialSite reports whether a host is a social site, whose account pages are listed but
// never strong: an account may be a couple's or a studio's.
func rehomeSocialSite(host string) bool {
	for _, site := range []string{"twitter.com", "x.com", "instagram.com", "onlyfans.com", "fansly.com", "tiktok.com", "reddit.com"} {
		if host == site || strings.HasSuffix(host, "."+site) {
			return true
		}
	}
	return false
}

// rehomeSlugPage reports whether a ThePornDB performer page names its performer by slug rather
// than by ID: it is listed, never strong, since only an ID names one performer for certain.
func rehomeSlugPage(host, normalized string) bool {
	return (host == "theporndb.net" || strings.HasSuffix(host, ".theporndb.net")) && !stashBoxIDPage(normalized)
}

// rehomeIAFDPagesOf reads the IAFD person pages a normalized link names: /person.rme/id=<id> or
// /person.rme/perfid=<slug>/gender=<g>/<name>.htm, or the oldest /person.asp?perfid=…&gender=…
// (or ?id=…). The path is read percent-unescaped, as performerPageOf reads it. A link giving both
// an id= and a perfid= is both pages, so either form still compares. Any other query is ignored:
// it is not part of who the page names.
func rehomeIAFDPagesOf(normalized string) []rehomeIAFDPage {
	host, rest, _ := strings.Cut(normalized, "/")
	if host != "iafd.com" && !strings.HasSuffix(host, ".iafd.com") {
		return nil
	}
	path, rawQuery, _ := strings.Cut(rest, "?")
	var segments []string
	for _, segment := range strings.Split(path, "/") {
		decoded, err := url.PathUnescape(segment)
		if err != nil {
			return nil
		}
		if decoded = strings.TrimSpace(decoded); decoded != "" {
			segments = append(segments, decoded)
		}
	}
	values := map[string]string{}
	switch {
	case len(segments) == 1 && strings.EqualFold(segments[0], "person.asp"):
		query, err := url.ParseQuery(rawQuery)
		if err != nil {
			return nil
		}
		for _, name := range []string{"id", "perfid", "gender"} {
			values[name] = strings.ToLower(strings.TrimSpace(query.Get(name)))
		}
	case len(segments) > 1 && strings.EqualFold(segments[0], "person.rme"):
		for _, segment := range segments[1:] {
			name, value, found := strings.Cut(strings.ToLower(segment), "=")
			if found && value != "" && values[name] == "" {
				values[name] = value
			}
		}
	default:
		return nil
	}
	var pages []rehomeIAFDPage
	if values["id"] != "" {
		pages = append(pages, rehomeIAFDPage{kind: "id", key: values["id"], url: normalized})
	}
	if values["perfid"] != "" {
		pages = append(pages, rehomeIAFDPage{kind: "perfid", key: values["perfid"], gender: values["gender"], url: normalized})
	}
	return pages
}

// rehomeIAFDGenderConflicts is the perfid slugs that the moving ID's pages (mine) and the record's
// (theirs: every one of its IDs' pages together) give more than one gender for, counting both sides
// together: a page without its gender agrees with one that gives it only while no page of the
// moving ID or of any of the record's IDs gives that person the other gender. Two genders split
// across two of the record's IDs are a conflict too.
func rehomeIAFDGenderConflicts(mine, theirs []rehomeIAFDPage) map[string]bool {
	genders := map[string]map[string]bool{}
	present := map[string][2]bool{}
	for side, pages := range [][]rehomeIAFDPage{mine, theirs} {
		for _, page := range pages {
			if page.kind != "perfid" {
				continue
			}
			seen := present[page.key]
			seen[side] = true
			present[page.key] = seen
			if page.gender == "" {
				continue
			}
			if genders[page.key] == nil {
				genders[page.key] = map[string]bool{}
			}
			genders[page.key][page.gender] = true
		}
	}
	conflicts := map[string]bool{}
	for slug, seen := range present {
		if seen[0] && seen[1] && len(genders[slug]) > 1 {
			conflicts[slug] = true
		}
	}
	return conflicts
}

// sameIAFDPerson reports whether two IAFD pages of the same form name one person. A perfid page
// that leaves out its gender agrees with one that gives it, unless the slug is in genderConflicts
// (rehomeIAFDGenderConflicts): then no page of it agrees. Pages of two forms (id= and perfid=)
// are never compared: the data does not say whether they are one person.
func sameIAFDPerson(first, second rehomeIAFDPage, genderConflicts map[string]bool) bool {
	if first.kind != second.kind || first.key != second.key {
		return false
	}
	return first.kind != "perfid" ||
		!genderConflicts[first.key] && (first.gender == "" || second.gender == "" || first.gender == second.gender)
}

// compareRehomeIAFD compares the moving ID's IAFD pages with one other ID's: agree is a pair of
// pages naming one person, conflict a pair naming two (as value, other). A perfid slug in
// genderConflicts (rehomeIAFDGenderConflicts over the moving ID and the whole record) is a
// conflict whatever else agrees; otherwise a form both give conflicts when no page of that form
// agrees.
func compareRehomeIAFD(mine, theirs []rehomeIAFDPage, genderConflicts map[string]bool) (agree, conflict [2]string) {
	for _, page := range mine {
		if index := slices.IndexFunc(theirs, func(candidate rehomeIAFDPage) bool {
			return sameIAFDPerson(page, candidate, genderConflicts)
		}); index >= 0 {
			agree = [2]string{page.url, theirs[index].url}
			break
		}
	}
	// The line of a gender conflict shows a page of one gender against the other's where the
	// two IDs give them, and against the slug's first page otherwise.
	for _, page := range mine {
		if page.kind != "perfid" || !genderConflicts[page.key] {
			continue
		}
		ofSlug := func(candidate rehomeIAFDPage) bool { return candidate.kind == "perfid" && candidate.key == page.key }
		index := slices.IndexFunc(theirs, func(candidate rehomeIAFDPage) bool {
			return ofSlug(candidate) && page.gender != "" && candidate.gender != "" && candidate.gender != page.gender
		})
		if index < 0 {
			index = slices.IndexFunc(theirs, ofSlug)
		}
		if index >= 0 {
			return agree, [2]string{page.url, theirs[index].url}
		}
	}
	for _, kind := range []string{"id", "perfid"} {
		ofKind := func(pages []rehomeIAFDPage) []rehomeIAFDPage {
			return slices.DeleteFunc(slices.Clone(pages), func(page rehomeIAFDPage) bool { return page.kind != kind })
		}
		mineOfKind, theirsOfKind := ofKind(mine), ofKind(theirs)
		if len(mineOfKind) == 0 || len(theirsOfKind) == 0 || slices.ContainsFunc(mineOfKind, func(page rehomeIAFDPage) bool {
			return slices.ContainsFunc(theirsOfKind, func(candidate rehomeIAFDPage) bool {
				return sameIAFDPerson(page, candidate, genderConflicts)
			})
		}) {
			continue
		}
		return agree, [2]string{mineOfKind[0].url, theirsOfKind[0].url}
	}
	return agree, conflict
}

// compareRehomeProfile compares the moving ID's facts with each of a record's IDs (others), as
// lines naming record. strong is a full birth date within a day, the same IAFD person, or a
// shared page of one person; block is a birth date or IAFD person of the same form that any one
// of the record's IDs gives differently, even when another of its IDs agrees.
func compareRehomeProfile(moving rehomeProfileFacts, others []rehomeProfileFacts, record string) (lines []PerformerRehomeProfileEvidence, strong, block bool) {
	line := func(field string, agrees bool, value, otherValue string) {
		lines = append(lines, PerformerRehomeProfileEvidence{Field: field, Record: record, Agrees: agrees, Value: value,
			Other: otherValue})
	}
	if moving.hasBirth {
		var agreeing, conflicting *rehomeBirthDate
		for index := range others {
			if !others[index].hasBirth {
				continue
			}
			date := &others[index].birth
			switch agrees, isStrong := compareRehomeBirthDates(moving.birth, *date); {
			case agrees && isStrong:
				if !strong {
					agreeing = date
				}
				strong = true
			case agrees:
				if agreeing == nil {
					agreeing = date
				}
			case conflicting == nil:
				conflicting = date
			}
		}
		if agreeing != nil {
			line("birth_date", true, moving.birth.text, agreeing.text)
		}
		if conflicting != nil {
			line("birth_date", false, moving.birth.text, conflicting.text)
			block = true
		}
	}
	if len(moving.iafd) > 0 {
		var agreeing, conflicting [2]string
		var record []rehomeIAFDPage
		for _, other := range others {
			record = append(record, other.iafd...)
		}
		genderConflicts := rehomeIAFDGenderConflicts(moving.iafd, record)
		for _, other := range others {
			agree, conflict := compareRehomeIAFD(moving.iafd, other.iafd, genderConflicts)
			if agreeing[0] == "" {
				agreeing = agree
			}
			if conflicting[0] == "" {
				conflicting = conflict
			}
		}
		if agreeing[0] != "" {
			line("iafd_url", true, agreeing[0], agreeing[1])
			strong = true
		}
		if conflicting[0] != "" {
			line("iafd_url", false, conflicting[0], conflicting[1])
			block = true
		}
	}
	shared := func(links []string) string {
		for _, link := range links {
			if slices.ContainsFunc(others, func(other rehomeProfileFacts) bool {
				return slices.Contains(other.pages, link) || slices.Contains(other.accounts, link)
			}) {
				return link
			}
		}
		return ""
	}
	if link := shared(moving.pages); link != "" {
		line("profile_url", true, link, link)
		strong = true
	} else if link := shared(moving.accounts); link != "" {
		// A social account (a couple or a studio may share one) or a ThePornDB slug page is listed,
		// never strong.
		line("profile_url", true, link, link)
	}
	compareText := func(field, value string, otherValue func(rehomeProfileFacts) string) {
		if value == "" {
			return
		}
		first := ""
		for _, other := range others {
			switch candidate := otherValue(other); {
			case candidate == "":
			case candidate == value:
				line(field, true, value, value)
				return
			case first == "":
				first = candidate
			}
		}
		if first != "" {
			line(field, false, value, first)
		}
	}
	compareText("country", moving.country, func(other rehomeProfileFacts) string { return other.country })
	if moving.height > 0 {
		first, agrees := 0, false
		for _, other := range others {
			if other.height <= 0 {
				continue
			}
			if max(other.height-moving.height, moving.height-other.height) <= rehomeProfileHeightTolerance {
				first, agrees = other.height, true
				break
			}
			if first == 0 {
				first = other.height
			}
		}
		if first > 0 {
			line("height_cm", agrees, strconv.Itoa(moving.height), strconv.Itoa(first))
		}
	}
	compareText("gender", moving.gender, func(other rehomeProfileFacts) string { return other.gender })
	compareText("eye_color", moving.eye, func(other rehomeProfileFacts) string { return other.eye })
	return lines, strong, block
}

// rehomeProfileByID is each held ID's profile from its fetch's newest claim of each field the
// move compares, by alias key.
func rehomeProfileByID(claims []splitClaim) map[string]map[string]string {
	type newest struct{ value, createdAt, id string }
	latest := map[string]map[string]newest{}
	for _, claim := range claims {
		if claim.belongs == "" || !slices.Contains(rehomeProfileFields, claim.field) {
			continue
		}
		if latest[claim.belongs] == nil {
			latest[claim.belongs] = map[string]newest{}
		}
		current, seen := latest[claim.belongs][claim.field]
		if !seen || claim.createdAt > current.createdAt || claim.createdAt == current.createdAt && claim.id > current.id {
			latest[claim.belongs][claim.field] = newest{value: claim.value, createdAt: claim.createdAt, id: claim.id}
		}
	}
	profiles := make(map[string]map[string]string, len(latest))
	for key, fields := range latest {
		profiles[key] = map[string]string{}
		for field, value := range fields {
			profiles[key][field] = value.value
		}
	}
	return profiles
}

// rehomeProfileVerdict compares the moving ID's profile (movingKey of the source's claims) with
// each of the source's other IDs and each of the destination's, and returns the lines
// (destination first) and the verdict. A conflict anywhere never leaves the verdict empty: only
// stays or blocked follow it, and both stop an automatic move.
func rehomeProfileVerdict(sourceClaims []splitClaim, movingKey string, destinationClaims []splitClaim) ([]PerformerRehomeProfileEvidence, string) {
	sourceProfiles := rehomeProfileByID(sourceClaims)
	moving := rehomeProfileFactsOf(sourceProfiles[movingKey])
	var others []rehomeProfileFacts
	for _, key := range slices.Sorted(maps.Keys(sourceProfiles)) {
		if key != movingKey {
			others = append(others, rehomeProfileFactsOf(sourceProfiles[key]))
		}
	}
	destinationProfiles := rehomeProfileByID(destinationClaims)
	var destinations []rehomeProfileFacts
	for _, key := range slices.Sorted(maps.Keys(destinationProfiles)) {
		destinations = append(destinations, rehomeProfileFactsOf(destinationProfiles[key]))
	}
	destinationLines, destinationStrong, destinationBlock := compareRehomeProfile(moving, destinations,
		PerformerRehomeProfileDestination)
	sourceLines, sourceStrong, sourceBlock := compareRehomeProfile(moving, others, PerformerRehomeProfileSource)
	return append(destinationLines, sourceLines...), rehomeProfileDecision(sourceStrong, sourceBlock, destinationStrong,
		destinationBlock)
}

// rehomeProfileDecision is the verdict of the two comparisons (see the top of this file).
func rehomeProfileDecision(sourceStrong, sourceBlock, destinationStrong, destinationBlock bool) string {
	switch {
	case sourceStrong && !destinationStrong && !destinationBlock:
		return PerformerRehomeProfileStays
	case sourceBlock || destinationBlock:
		return PerformerRehomeProfileBlocked
	case destinationStrong:
		return PerformerRehomeProfileSupported
	}
	return ""
}
