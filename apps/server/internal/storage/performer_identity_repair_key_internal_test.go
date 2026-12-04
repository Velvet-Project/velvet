package storage

import (
	"encoding/json"
	"maps"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"
)

// performerRepairKeyFields is what performerRepairKey does with every field of a repair action,
// by the field's type and name:
//
//   - keyed: the apply writes it, or a later check reads it from what the apply wrote, so changing
//     it alone changes the key;
//   - ignored: made again by every preview, a name as read, or an observation time; changing it
//     alone leaves the key;
//   - renamed: the ID of a record the split creates, which every preview makes again; renaming it
//     everywhere it appears leaves the key;
//   - kind: the action's kind, the key's first part;
//   - holds: a field holding structs (a struct, or a pointer, slice or array of them), whose own
//     fields are listed by their type. Listing it too makes a new field that holds a struct type
//     already listed show here, and the fixtures must set it, so its fields' check covers it.
//
// A field missing here fails TestPerformerRepairKeyCoversEveryWrittenField whether or not its
// fixtures set it (the audit reads the action's types), so a field added to an action must be
// added to the key, or here with the reason the key leaves it out; and a field listed here must be
// set by the fixtures, so the test can check what changing it does.
var performerRepairKeyFields = map[string]string{
	"PerformerRepairAction.Kind": "kind",

	// Fields holding structs, whose fields are listed below by their types.
	"PerformerRepairAction.Correction":                 "holds",
	"PerformerRepairAction.Proposals":                  "holds",
	"PerformerRepairAction.Split":                      "holds",
	"PerformerIdentityCorrection.Agreeing":             "holds",
	"PerformerIdentityCorrection.Aliases":              "holds",
	"PerformerIdentityCorrection.Contradicting":        "holds",
	"PerformerIdentityCorrection.Credits":              "holds",
	"PerformerIdentityCorrection.Disagreeing":          "holds",
	"PerformerIdentityCorrection.FoldedContradictions": "holds",
	"PerformerIdentityCorrection.OperatorReview":       "holds",
	"PerformerIdentityCorrection.RetainedCredits":      "holds",
	"PerformerIdentityCorrection.SceneSuppressions":    "holds",
	"PerformerIdentityCorrection.StaleIDs":             "holds",
	"PerformerIdentityCorrection.Unconfirmed":          "holds",
	"PerformerIdentityCorrection.ProfileEvidence":      "holds",
	"PerformerNameOnlyRecord.Studios":                  "holds",
	"PerformerNameOnlyReview.SharedNetworks":           "holds",
	"PerformerNameOnlyStudio.Network":                  "holds",
	"PerformerRepairSplit.Credits":                     "holds",
	"PerformerRepairSplit.NameOnlyRecords":             "holds",
	"PerformerRepairSplit.NameOnlyReviews":             "holds",
	"PerformerRepairSplit.Plan":                        "holds",
	"PerformerSplitPlan.Groups":                        "holds",
	"PerformerSplitPlan.StaleIDs":                      "holds",
	"performerCreditChange.After":                      "holds",
	"performerCreditChange.Before":                     "holds",
	"performerCreditState.Owners":                      "holds",
	"performerStaleID.Evidence":                        "holds",

	"PerformerIdentityCorrection.SourceID":        "keyed",
	"PerformerIdentityCorrection.SourceName":      "ignored", // a name as read; the apply writes no name
	"PerformerIdentityCorrection.DestinationID":   "keyed",
	"PerformerIdentityCorrection.DestinationName": "ignored", // a name as read
	"PerformerIdentityCorrection.Claims":          "ignored", // claim IDs: a provider refresh makes them again
	"PerformerIdentityCorrection.RetireSource":    "keyed",
	"PerformerIdentityCorrection.Proposal":        "keyed",
	"PerformerIdentityCorrection.Rule":            "keyed",
	"PerformerIdentityCorrection.Majority":        "keyed",
	"PerformerIdentityCorrection.Undone":          "keyed",
	"PerformerIdentityCorrection.ReopenedAt":      "keyed",
	"PerformerIdentityCorrection.ClosedProposals": "keyed",
	"PerformerIdentityCorrection.SceneUndoID":     "keyed",
	// Match Review reads the stored verdict to choose the card's decisions.
	"PerformerIdentityCorrection.ProfileVerdict": "keyed",

	// A profile as read and shown on the card; what it decides is the verdict and the proposal.
	"PerformerRehomeProfileEvidence.Field":  "ignored",
	"PerformerRehomeProfileEvidence.Record": "ignored",
	"PerformerRehomeProfileEvidence.Agrees": "ignored",
	"PerformerRehomeProfileEvidence.Value":  "ignored",
	"PerformerRehomeProfileEvidence.Other":  "ignored",

	"catalogMergeAlias.Namespace":  "keyed",
	"catalogMergeAlias.ExternalID": "keyed",

	"performerStaleID.Namespace":  "keyed",
	"performerStaleID.ExternalID": "keyed",
	"performerStaleID.CreatedAt":  "keyed", // the detach deletes the ID only with this attach time

	"performerRehomeScene.SceneID":   "keyed",
	"performerRehomeScene.Competing": "keyed",   // a later scene-rule check reads it from a stored card
	"performerRehomeScene.NameKey":   "ignored", // the record's name, as read
	"performerRehomeScene.ClaimIDs":  "ignored", // claim IDs

	"performerSceneSuppression.SceneID":          "keyed",
	"performerSceneSuppression.ProviderID":       "keyed",
	"performerSceneSuppression.EntityID":         "keyed",
	"performerSceneSuppression.RetainedEntityID": "keyed",

	"performerMoveReview.ID":         "keyed",
	"performerMoveReview.ReviewedBy": "keyed",
	"performerMoveReview.Evidence":   "keyed",
	"performerMoveReview.Settled":    "keyed",
	"performerMoveReview.ReviewedAt": "ignored", // a time
	"performerMoveReview.UpdatedAt":  "ignored", // a time

	"performerCreditChange.SceneID":   "keyed",
	"performerCreditChange.EntityID":  "keyed",
	"performerCreditState.Position":   "keyed",
	"performerCreditOwner.ProviderID": "keyed",
	"performerCreditOwner.Active":     "keyed",
	"performerCreditOwner.CreatedAt":  "ignored", // the observation's time, which a provider refresh renews

	"PerformerRepairSplit.NewEntities":    "renamed",
	"PerformerRepairSplit.ProposedPeople": "keyed",
	"PerformerSplitPlan.EntityID":         "keyed",
	"PerformerSplitPlan.Ambiguous":        "keyed",
	"PerformerSplitPlan.Unmatched":        "keyed",
	"PerformerSplitGroup.IDs":             "keyed",
	"PerformerSplitGroup.Name":            "keyed",
	"PerformerSplitGroup.Scenes":          "keyed",
	"PerformerSplitGroup.Keeps":           "keyed",

	"PerformerNameOnlyRecord.EntityID":         "keyed", // the record it names, by its group
	"PerformerNameOnlyRecord.Name":             "ignored",
	"PerformerNameOnlyRecord.ProviderIDs":      "keyed",
	"PerformerNameOnlyRecord.SceneCount":       "keyed",
	"PerformerNameOnlyStudio.ID":               "keyed",
	"PerformerNameOnlyStudio.Name":             "ignored",
	"PerformerRepairStudio.ID":                 "keyed",
	"PerformerRepairStudio.Name":               "ignored",
	"PerformerNameOnlyReview.NewEntityID":      "keyed", // the record it names, by its group
	"PerformerNameOnlyReview.ExistingEntityID": "keyed",
}

// keyCoverageCorrection is a correction with every field set, its slices one element each.
func keyCoverageCorrection() PerformerIdentityCorrection {
	position := func(n int) *int { return &n }
	at := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	scene := func(id string) []performerRehomeScene {
		return []performerRehomeScene{{SceneID: id, NameKey: "ana", ClaimIDs: []string{"claim-" + id}, Competing: true}}
	}
	owners := func(created string) []performerCreditOwner {
		return []performerCreditOwner{{ProviderID: "provider-s", CreatedAt: created, Active: true}}
	}
	return PerformerIdentityCorrection{SourceID: "src", SourceName: "Ana", DestinationID: "dst", DestinationName: "Ana B",
		StaleIDs: []performerStaleID{{Namespace: "theporndb", ExternalID: "old", CreatedAt: "t0", Evidence: scene("s-stale")}},
		Aliases:  []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "moving"}},
		Claims:   []string{"claim-move"},
		Agreeing: scene("s-agree"), Disagreeing: scene("s-disagree"), RetainedCredits: scene("s-retained"),
		SceneSuppressions: []performerSceneSuppression{{SceneID: "s-retained", ProviderID: "provider-t",
			EntityID: "dst", RetainedEntityID: "src"}},
		SceneUndoID: "s-undo", FoldedContradictions: scene("s-folded"), Contradicting: scene("s-contra"),
		Unconfirmed: scene("s-unconfirmed"), Majority: true, Rule: "rule", ClosedProposals: []string{"card-1"},
		Credits: []performerCreditChange{{SceneID: "s-agree", EntityID: "src",
			Before: performerCreditState{Position: position(1), Owners: owners("t1")},
			After:  performerCreditState{Position: position(2), Owners: owners("t2")}}},
		RetireSource: true, Proposal: "proposal",
		OperatorReview: &performerMoveReview{ID: "review", ReviewedBy: "admin", ReviewedAt: &at, UpdatedAt: at,
			Evidence: "evidence", Settled: "settled"},
		Undone: true, ReopenedAt: "t3", ProfileVerdict: PerformerRehomeProfileStays,
		ProfileEvidence: []PerformerRehomeProfileEvidence{{Field: "birth_date", Record: PerformerRehomeProfileSource, Agrees: true,
			Value: "1995-03-04", Other: "1995-03-04"}}}
}

// keyCoverageSplit is a split with every field set.
func keyCoverageSplit() *PerformerRepairSplit {
	position := func(n int) *int { return &n }
	return &PerformerRepairSplit{NewEntities: []string{"new-1"},
		Plan: PerformerSplitPlan{EntityID: "rec", Ambiguous: true, Unmatched: 1,
			Groups: []PerformerSplitGroup{{IDs: []string{"stashdb:keep"}, Name: "Ana", Scenes: []string{"s-keep"}, Keeps: true},
				{IDs: []string{"theporndb:two"}, Name: "Ana Two", Scenes: []string{"s-new"}}},
			StaleIDs: []performerStaleID{{Namespace: "theporndb", ExternalID: "old", CreatedAt: "t0",
				Evidence: []performerRehomeScene{{SceneID: "s-stale", NameKey: "ana", ClaimIDs: []string{"claim-stale"}}}}}},
		Credits: []performerCreditChange{{SceneID: "s-new", EntityID: "new-1",
			Before: performerCreditState{Owners: []performerCreditOwner{{ProviderID: "provider-s", CreatedAt: "t1"}}},
			After:  performerCreditState{Position: position(0), Owners: []performerCreditOwner{{ProviderID: "provider-t", CreatedAt: "t2", Active: true}}}}},
		NameOnlyRecords: []PerformerNameOnlyRecord{{EntityID: "new-1", Name: "Ana Two", ProviderIDs: []string{"theporndb:two"},
			SceneCount: 1, Studios: []PerformerNameOnlyStudio{{ID: "studio-1", Name: "Studio",
				Network: &PerformerRepairStudio{ID: "network-1", Name: "Network"}}}}},
		NameOnlyReviews: []PerformerNameOnlyReview{{NewEntityID: "new-1", ExistingEntityID: "other",
			SharedNetworks: []PerformerRepairStudio{{ID: "network-2", Name: "Network Two"}}}},
		ProposedPeople: []string{"stashdb:person"}}
}

// keyCoverageLeaf is one value of an action at a field: a string, number, boolean, time or map,
// or, with holder, a field holding structs whose own fields are leaves too.
type keyCoverageLeaf struct {
	field  string
	value  reflect.Value
	holder bool
}

// keyCoverageHoldsStruct reports whether a field of type t holds structs: a struct other than a
// time, or a pointer, slice or array of them.
func keyCoverageHoldsStruct(t reflect.Type) bool {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array {
		t = t.Elem()
	}
	return t.Kind() == reflect.Struct && t != reflect.TypeFor[time.Time]()
}

// keyCoverageLeaves are the values at value, a pointer to a struct, in a fixed order, each named
// by its field's type and name; a slice's or array's elements are named by its field, a map is
// one value, named by its field, and a field holding structs is a holder leaf when it holds any
// (keyCoverageTypeFields names the same fields from the types).
func keyCoverageLeaves(value any) []keyCoverageLeaf {
	var leaves []keyCoverageLeaf
	timeType := reflect.TypeFor[time.Time]()
	var walk func(value reflect.Value, field string)
	walk = func(value reflect.Value, field string) {
		switch {
		case value.Type() == timeType:
			leaves = append(leaves, keyCoverageLeaf{field, value, false})
			return
		case value.Kind() == reflect.Pointer:
			if !value.IsNil() {
				walk(value.Elem(), field)
			}
		case value.Kind() == reflect.Slice || value.Kind() == reflect.Array:
			for i := range value.Len() {
				walk(value.Index(i), field)
			}
		case value.Kind() == reflect.Map:
			// An empty map, like an empty slice, sets nothing.
			if value.Len() > 0 {
				leaves = append(leaves, keyCoverageLeaf{field, value, false})
			}
		case value.Kind() == reflect.Struct:
			for i := range value.NumField() {
				f := value.Type().Field(i)
				if !keyCoverageEncoded(f) {
					continue // not in a preview: the round trip drops it
				}
				name := value.Type().Name() + "." + f.Name
				if f.Anonymous {
					name = field
				} else if keyCoverageHoldsStruct(f.Type) {
					held := value.Field(i)
					if held.Kind() == reflect.Struct || held.Kind() == reflect.Pointer && !held.IsNil() ||
						(held.Kind() == reflect.Slice || held.Kind() == reflect.Array) && held.Len() > 0 {
						leaves = append(leaves, keyCoverageLeaf{name, held, true})
					}
				}
				walk(value.Field(i), name)
			}
		default:
			leaves = append(leaves, keyCoverageLeaf{field, value, false})
		}
	}
	walk(reflect.ValueOf(value).Elem(), "")
	return leaves
}

// keyCoverageEncoded reports whether a preview holds the field: an exported field, or, as
// encoding/json promotes its exported fields, an embedded struct of an unexported type.
func keyCoverageEncoded(f reflect.StructField) bool {
	return f.IsExported() || f.Anonymous && f.Type.Kind() == reflect.Struct
}

// keyCoverageTypeFields are the fields of typ, named as keyCoverageLeaves names them, read from
// the types alone, recursively through structs, pointers, slices, arrays and maps, so a field
// shows whether or not a value sets it. A field holding values (a string, number, boolean or
// time, or a pointer, list or map of them) is named itself; a field holding structs is named
// itself and by those structs' fields. A map is one value, so a map field is named itself, and a struct among
// its keys or elements is walked too: the value check cannot reach into a map, so such a struct's
// fields show as listed but never set, and the test fails until it is taught them.
func keyCoverageTypeFields(typ reflect.Type) []string {
	timeType := reflect.TypeFor[time.Time]()
	fields := map[string]bool{}
	walked := map[reflect.Type]bool{}
	var walk func(t reflect.Type, field string)
	walk = func(t reflect.Type, field string) {
		switch {
		case t == timeType:
			fields[field] = true
		case t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice || t.Kind() == reflect.Array:
			walk(t.Elem(), field)
		case t.Kind() == reflect.Map:
			fields[field] = true
			for _, inner := range []reflect.Type{t.Key(), t.Elem()} {
				if keyCoverageHoldsStruct(inner) {
					walk(inner, field)
				}
			}
		case t.Kind() == reflect.Struct:
			if walked[t] {
				return
			}
			walked[t] = true
			for i := range t.NumField() {
				f := t.Field(i)
				if !keyCoverageEncoded(f) {
					continue // not in a preview: the round trip drops it
				}
				name := t.Name() + "." + f.Name
				if f.Anonymous {
					name = field
				} else if keyCoverageHoldsStruct(f.Type) {
					fields[name] = true
				}
				walk(f.Type, name)
			}
		default:
			fields[field] = true
		}
	}
	walk(typ, "")
	return slices.Sorted(maps.Keys(fields))
}

// keyCoverageAudit is what is wrong with a list of fields (performerRepairKeyFields) for the
// struct typ, given the fields the fixtures set: a field of the type the list does not have, set
// or not; a listed field the type does not have; and a listed field no fixture sets.
func keyCoverageAudit(typ reflect.Type, fields map[string]string, set map[string]bool) []string {
	var problems []string
	typed := keyCoverageTypeFields(typ)
	for _, field := range typed {
		if _, ok := fields[field]; !ok {
			problems = append(problems, field+" is not in performerRepairKeyFields: add it to the key, or to the list with the reason the key leaves it out")
		}
	}
	for _, field := range slices.Sorted(maps.Keys(fields)) {
		switch {
		case !slices.Contains(typed, field):
			problems = append(problems, field+" is listed but no action has it")
		case !set[field]:
			problems = append(problems, field+" is listed but no fixture sets it, so what changing it does is not checked")
		}
	}
	return problems
}

func keyCoverageChange(value reflect.Value) {
	switch value.Kind() {
	case reflect.String:
		value.SetString(value.String() + "-changed")
	case reflect.Bool:
		value.SetBool(!value.Bool())
	case reflect.Int:
		value.SetInt(value.Int() + 1)
	case reflect.Struct: // time.Time
		value.Set(reflect.ValueOf(value.Interface().(time.Time).Add(time.Hour)))
	case reflect.Map:
		if value.Type().Key().Kind() != reflect.String {
			panic("no change for a map keyed by " + value.Type().Key().Kind().String())
		}
		changed := reflect.MakeMap(value.Type())
		for iter := value.MapRange(); iter.Next(); {
			changed.SetMapIndex(iter.Key(), iter.Value())
		}
		changed.SetMapIndex(reflect.ValueOf("changed").Convert(value.Type().Key()), reflect.Zero(value.Type().Elem()))
		value.Set(changed)
	default:
		panic("no change for " + value.Kind().String())
	}
}

func keyCoverageCopy(t *testing.T, action PerformerRepairAction) PerformerRepairAction {
	t.Helper()
	encoded, err := json.Marshal(action)
	if err != nil {
		t.Fatal(err)
	}
	var out PerformerRepairAction
	if err := json.Unmarshal(encoded, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

// Every field the apply writes is part of an action's substance, per kind: changing it alone
// changes the key. What every preview makes again (claim IDs, new records' IDs), names as read and
// observation times do not. The list of fields is performerRepairKeyFields; a field of an action's
// types it does not list fails here, whether or not a fixture sets it.
func TestPerformerRepairKeyCoversEveryWrittenField(t *testing.T) {
	t.Parallel()
	key := func(action PerformerRepairAction) string {
		t.Helper()
		key, err := performerRepairKey(action)
		if err != nil {
			t.Fatal(err)
		}
		return key
	}
	actions := map[string]PerformerRepairAction{
		"split_proposal":        {Kind: "split_proposal", Split: keyCoverageSplit()},
		"rehome_proposal":       {Kind: "rehome_proposal", Proposals: []PerformerIdentityCorrection{keyCoverageCorrection()}},
		performerNameOnlyDetach: {Kind: performerNameOnlyDetach, Split: keyCoverageSplit()},
		"split":                 {Kind: "split", Split: keyCoverageSplit()},
		"detach_stale_ids":      {Kind: "detach_stale_ids", Split: keyCoverageSplit()},
	}
	for _, kind := range []string{"rehome", "stale_credit", performerSceneCreditFold} {
		c := keyCoverageCorrection()
		actions[kind] = PerformerRepairAction{Kind: kind, Correction: &c}
	}
	seen := map[string]bool{}
	for kind, base := range actions {
		base = keyCoverageCopy(t, base)
		want := key(base)
		for index, leaf := range keyCoverageLeaves(&base) {
			seen[leaf.field] = true
			class, ok := performerRepairKeyFields[leaf.field]
			if !ok {
				continue // the audit below names it
			}
			if leaf.holder != (class == "holds") {
				t.Errorf("%s: %s is listed as %s, but it %s structs", kind, leaf.field, class,
					map[bool]string{true: "holds", false: "does not hold"}[leaf.holder])
				continue
			}
			changed := keyCoverageCopy(t, base)
			switch class {
			case "kind", "holds":
				continue
			case "renamed":
				// Every preview makes the ID again: rename it everywhere it appears.
				old := leaf.value.String()
				encoded, _ := json.Marshal(changed)
				renamed := strings.ReplaceAll(string(encoded), `"`+old+`"`, `"`+old+`-again"`)
				changed = PerformerRepairAction{}
				if err := json.Unmarshal([]byte(renamed), &changed); err != nil {
					t.Fatal(err)
				}
			default:
				keyCoverageChange(keyCoverageLeaves(&changed)[index].value)
			}
			got := key(changed)
			if class == "keyed" && got == want {
				t.Errorf("%s: changing %s leaves the key %s", kind, leaf.field, want)
			}
			if class != "keyed" && got != want {
				t.Errorf("%s: changing %s (%s) changes the key:\n%s\n%s", kind, leaf.field, class, want, got)
			}
		}
	}
	for _, problem := range keyCoverageAudit(reflect.TypeFor[PerformerRepairAction](), performerRepairKeyFields, seen) {
		t.Error(problem)
	}
}

// keyCoverageProbe and the types it holds stand for an action with a field of every shape the
// audit walks.
type keyCoverageProbe struct {
	Listed  string
	Items   []keyCoverageProbeItem
	Pointer *keyCoverageProbeItem
	Fixed   [2]keyCoverageProbeItem
	Lookup  map[string]keyCoverageProbeItem
	Names   map[string]string
	Times   []time.Time
	keyCoverageProbeEmbedded
	hidden string
}

type keyCoverageProbeItem struct {
	Deep string
	Back *keyCoverageProbe // a cycle the walk ends
}

type keyCoverageProbeEmbedded struct{ Inner int }

// The audit reads the types, so a field no fixture sets still has to be listed: an unset slice,
// pointer, array or map of structs, and an unset map, each fail it; and a value with maps and
// arrays walks without a panic.
func TestKeyCoverageAuditFailsAnUnlistedFieldNoFixtureSets(t *testing.T) {
	t.Parallel()
	typ := reflect.TypeFor[keyCoverageProbe]()
	if got, want := keyCoverageTypeFields(typ), []string{"keyCoverageProbe.Fixed", "keyCoverageProbe.Items", "keyCoverageProbe.Listed",
		"keyCoverageProbe.Lookup", "keyCoverageProbe.Names", "keyCoverageProbe.Pointer", "keyCoverageProbe.Times",
		"keyCoverageProbeEmbedded.Inner", "keyCoverageProbeItem.Back", "keyCoverageProbeItem.Deep"}; !slices.Equal(got, want) {
		t.Fatalf("fields = %v, want %v", got, want)
	}
	// Only Listed is set, and only Listed is listed.
	probe := keyCoverageProbe{Listed: "x", hidden: "y"}
	set := map[string]bool{}
	for _, leaf := range keyCoverageLeaves(&probe) {
		set[leaf.field] = true
	}
	// The zero array and its elements, and the embedded field, are values too; empty lists, maps
	// and nil pointers are not.
	if !set["keyCoverageProbe.Listed"] || !set["keyCoverageProbe.Fixed"] || !set["keyCoverageProbeItem.Deep"] ||
		!set["keyCoverageProbeEmbedded.Inner"] || set["keyCoverageProbe.Names"] || set["keyCoverageProbe.Lookup"] ||
		set["keyCoverageProbe.Items"] || set["keyCoverageProbe.Pointer"] || set["keyCoverageProbeItem.Back"] {
		t.Fatalf("set = %v", set)
	}
	problems := keyCoverageAudit(typ, map[string]string{"keyCoverageProbe.Listed": "keyed"}, map[string]bool{"keyCoverageProbe.Listed": true})
	unlisted := []string{"keyCoverageProbe.Fixed", "keyCoverageProbe.Items", "keyCoverageProbe.Lookup", "keyCoverageProbe.Names",
		"keyCoverageProbe.Pointer", "keyCoverageProbe.Times", "keyCoverageProbeEmbedded.Inner", "keyCoverageProbeItem.Back",
		"keyCoverageProbeItem.Deep"}
	for _, unlisted := range unlisted {
		if !slices.Contains(problems, unlisted+" is not in performerRepairKeyFields: add it to the key, or to the list with the reason the key leaves it out") {
			t.Errorf("the audit passes the unlisted, unset %s: %q", unlisted, problems)
		}
	}
	if len(problems) != len(unlisted) {
		t.Errorf("problems = %q", problems)
	}
	// A listed field no fixture sets, and a listed field the type lacks.
	problems = keyCoverageAudit(typ, map[string]string{"keyCoverageProbe.Listed": "keyed", "keyCoverageProbe.Lookup": "keyed",
		"keyCoverageProbe.Names": "keyed", "keyCoverageProbe.Times": "ignored", "keyCoverageProbeEmbedded.Inner": "keyed",
		"keyCoverageProbeItem.Deep": "keyed", "keyCoverageProbe.Gone": "keyed", "keyCoverageProbe.Fixed": "holds",
		"keyCoverageProbe.Items": "holds", "keyCoverageProbe.Pointer": "holds", "keyCoverageProbeItem.Back": "holds"}, set)
	if !slices.Equal(problems, []string{"keyCoverageProbe.Gone is listed but no action has it",
		"keyCoverageProbe.Items is listed but no fixture sets it, so what changing it does is not checked",
		"keyCoverageProbe.Lookup is listed but no fixture sets it, so what changing it does is not checked",
		"keyCoverageProbe.Names is listed but no fixture sets it, so what changing it does is not checked",
		"keyCoverageProbe.Pointer is listed but no fixture sets it, so what changing it does is not checked",
		"keyCoverageProbe.Times is listed but no fixture sets it, so what changing it does is not checked",
		"keyCoverageProbeItem.Back is listed but no fixture sets it, so what changing it does is not checked"}) {
		t.Errorf("problems = %q", problems)
	}
	// A map value walks as one value, and changes.
	probe.Names = map[string]string{"a": "b"}
	for _, leaf := range keyCoverageLeaves(&probe) {
		if leaf.field == "keyCoverageProbe.Names" {
			keyCoverageChange(leaf.value)
		}
	}
	if len(probe.Names) != 2 {
		t.Fatalf("names = %v", probe.Names)
	}
}

// constructedRepairPreview is a valid preview of actions, as if planned.
func constructedRepairPreview(actions ...PerformerRepairAction) PerformerIdentityRepairPreview {
	positions := make([]int, len(actions))
	for i := range positions {
		positions[i] = i
	}
	return performerRepairSubset(PerformerIdentityRepairPreview{Version: performerRepairVersion, LibraryID: defaultLibraryID,
		Inputs: "inputs", Actions: actions}, positions)
}

// heldBackOf is the reason the selection holds the fresh action at position back, "" when it
// applies it.
func heldBackOf(t *testing.T, fresh PerformerIdentityRepairPreview, approved PerformerIdentityRepairPreview) []string {
	t.Helper()
	selection, err := SelectApprovedPerformerRepairActions(fresh, []PerformerIdentityRepairPreview{approved})
	if err != nil {
		t.Fatal(err)
	}
	return slices.Clone(selection.reasons)
}

// A fresh plan that matches an approved one on everything but what an action now also writes, a
// scene-credit suppression or a scene of its evidence, holds that action back, with the actions
// linked to it; an unrelated approved action still applies.
func TestApprovedRepairHoldsBackAnActionThatGainedASuppressionOrScene(t *testing.T) {
	t.Parallel()
	position := func(n int) *int { return &n }
	scenes := func(ids ...string) []performerRehomeScene {
		out := []performerRehomeScene{}
		for _, id := range ids {
			out = append(out, performerRehomeScene{SceneID: id, ClaimIDs: []string{"claim-" + id}})
		}
		return out
	}
	removed := func(scene, entity string) performerCreditChange {
		owners := []performerCreditOwner{{ProviderID: "provider-t", Active: true}}
		return performerCreditChange{SceneID: scene, EntityID: entity,
			Before: performerCreditState{Position: position(0), Owners: owners}}
	}
	// The re-home of theporndb:abc from a to b: agreeing scenes s1 and s2, s1's credit retained, so
	// its only credit rows are s2's.
	rehome := func(change func(*PerformerIdentityCorrection)) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: "a", DestinationID: "b",
			Aliases:  []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "abc"}},
			Agreeing: scenes("s1", "s2"), RetainedCredits: scenes("s1"), Credits: []performerCreditChange{removed("s2", "a")}}
		if change != nil {
			change(&c)
		}
		return PerformerRepairAction{Kind: "rehome", Correction: &c}
	}
	stale := PerformerRepairAction{Kind: "stale_credit", Correction: &PerformerIdentityCorrection{SourceID: "a", DestinationID: "b",
		Agreeing: scenes("s3"), Credits: []performerCreditChange{removed("s3", "a")}}}
	// A scene-rule fold of c's credit on s4 into d, redirecting one non-Stash cast.
	fold := func(providers ...string) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: "c", DestinationID: "d", Rule: performerSceneCreditRule,
			Agreeing: scenes("s4"), Credits: []performerCreditChange{removed("s4", "c")}}
		for _, provider := range providers {
			c.SceneSuppressions = append(c.SceneSuppressions, performerSceneSuppression{SceneID: "s4", ProviderID: provider,
				EntityID: "c", RetainedEntityID: "d"})
		}
		return PerformerRepairAction{Kind: performerSceneCreditFold, Correction: &c}
	}
	// A majority re-home of e's ID to f on ten agreeing scenes and one contradicting one.
	majority := func(change func(*PerformerIdentityCorrection)) PerformerRepairAction {
		c := PerformerIdentityCorrection{SourceID: "e", DestinationID: "f", Majority: true,
			Aliases:  []catalogMergeAlias{{Namespace: "theporndb", ExternalID: "efg"}},
			Agreeing: scenes("m0", "m1", "m2", "m3", "m4", "m5", "m6", "m7", "m8", "m9"), Contradicting: scenes("mc"),
			Credits: []performerCreditChange{removed("m0", "e")}}
		if change != nil {
			change(&c)
		}
		return PerformerRepairAction{Kind: "rehome", Correction: &c}
	}
	unrelated := PerformerRepairAction{Kind: "stale_credit", Correction: &PerformerIdentityCorrection{SourceID: "x", DestinationID: "y",
		Agreeing: scenes("s9"), Credits: []performerCreditChange{removed("s9", "x")}}}
	approved := constructedRepairPreview(rehome(nil), stale, fold("provider-a"), majority(nil), unrelated)
	if reasons := heldBackOf(t, approved, approved); !slices.Equal(reasons, []string{"", "", "", "", ""}) {
		t.Fatalf("the approved plan itself is held back: %q", reasons)
	}
	for name, tc := range map[string]struct {
		fresh PerformerIdentityRepairPreview
		want  []string
	}{
		// Another cast on s1 gained the moved ID, and b is not linked there: the fresh re-home
		// also suppresses that cast's credit for b, with the same credit rows and scenes.
		"re-home with a new suppression on a retained scene": {
			fresh: constructedRepairPreview(rehome(func(c *PerformerIdentityCorrection) {
				c.SceneSuppressions = []performerSceneSuppression{{SceneID: "s1", ProviderID: "provider-x", EntityID: "b", RetainedEntityID: "a"}}
			}), stale, fold("provider-a"), majority(nil), unrelated),
			want: []string{PerformerRepairNotApproved, PerformerRepairLinkedToHeldBack, "", "", ""},
		},
		"re-home with one more retained scene": {
			fresh: constructedRepairPreview(rehome(func(c *PerformerIdentityCorrection) { c.RetainedCredits = scenes("s1", "s2") }),
				stale, fold("provider-a"), majority(nil), unrelated),
			want: []string{PerformerRepairNotApproved, PerformerRepairLinkedToHeldBack, "", "", ""},
		},
		// The fold's scene gained a non-Stash cast that is not an active owner of the losing
		// credit: one more suppression, the same credit rows.
		"fold with a new non-Stash cast": {
			fresh: constructedRepairPreview(rehome(nil), stale, fold("provider-a", "provider-b"), majority(nil), unrelated),
			want:  []string{"", "", PerformerRepairNotApproved, "", ""},
		},
		"majority re-home with an unconfirmed scene": {
			fresh: constructedRepairPreview(rehome(nil), stale, fold("provider-a"), majority(func(c *PerformerIdentityCorrection) {
				c.Unconfirmed = scenes("mu")
			}), unrelated),
			want: []string{"", "", "", PerformerRepairNotApproved, ""},
		},
		"majority re-home with another contradicting scene": {
			fresh: constructedRepairPreview(rehome(nil), stale, fold("provider-a"), majority(func(c *PerformerIdentityCorrection) {
				c.Contradicting = scenes("mc", "md")
			}), unrelated),
			want: []string{"", "", "", PerformerRepairNotApproved, ""},
		},
		"majority re-home with a folded contradiction": {
			fresh: constructedRepairPreview(rehome(nil), stale, fold("provider-a"), majority(func(c *PerformerIdentityCorrection) {
				c.FoldedContradictions = scenes("mc")
			}), unrelated),
			want: []string{"", "", "", PerformerRepairNotApproved, ""},
		},
	} {
		if got := heldBackOf(t, tc.fresh, approved); !slices.Equal(got, tc.want) {
			t.Errorf("%s: held back %q, want %q", name, got, tc.want)
		}
	}
}
