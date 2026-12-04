package extensions

import (
	"slices"
	"testing"
)

// A first-party update that only adds a newer generation
// of a contract family its resource already declares (home-rails.v8 beside
// home-rails.v1..v7) asks for nothing new and upgrades itself. Anything else
// is still a widening: a new family, a new resource, a generation that is not
// the highest, the same higher generation from a third-party or remote source,
// or a higher generation together with a new permission. It catches the
// relaxation reaching past first-party packages or past contract generations. In
// memory, well under a millisecond.
func TestABundledUpdateMayAddANewerGenerationOfADeclaredContract(t *testing.T) {
	homeRails := func(generations ...string) map[string][]string {
		contracts := make([]string, len(generations))
		for index, generation := range generations {
			contracts[index] = "home-rails.v" + generation
		}
		return map[string][]string{"home-rails": contracts}
	}
	running := Installation{Manifest: Manifest{Resources: []string{"home-rails"},
		ResourceContracts: homeRails("1", "2", "3", "4", "5", "6", "7")},
		GrantedPermissions: []Permission{PermissionTasksRun}}
	next := func(resources []string, contracts map[string][]string, permissions ...Permission) Manifest {
		return Manifest{Resources: resources, ResourceContracts: contracts,
			Permissions: append([]Permission{PermissionTasksRun}, permissions...)}
	}
	newer := next([]string{"home-rails"}, homeRails("1", "2", "3", "4", "5", "6", "7", "8"))
	for _, test := range []struct {
		name   string
		update Manifest
		origin UpdateOrigin
		want   []string
	}{
		{"a higher generation, bundled", newer, UpdateFromFirstParty, nil},
		{"two higher generations, bundled",
			next([]string{"home-rails"}, homeRails("6", "7", "8", "9")), UpdateFromFirstParty, nil},
		{"a higher generation from a third-party or remote source", newer, UpdateFromSource,
			[]string{"resourceContracts"}},
		{"a new family for the resource", next([]string{"home-rails"},
			map[string][]string{"home-rails": {"home-rails.v7", "home-feed.v1"}}), UpdateFromFirstParty,
			[]string{"resourceContracts"}},
		{"a new resource", next([]string{"home-rails", "saved-searches"}, map[string][]string{
			"home-rails": {"home-rails.v7"}, "saved-searches": {"saved-searches.v1"}}), UpdateFromFirstParty,
			[]string{"resources", "resourceContracts"}},
		{"dropping earlier generations", next([]string{"home-rails"},
			map[string][]string{"home-rails": {"home-rails.v7"}}),
			UpdateFromFirstParty, nil},
		{"a higher generation with a new permission",
			next([]string{"home-rails"}, homeRails("7", "8"), PermissionCatalogRead), UpdateFromFirstParty,
			[]string{"permissions"}},
	} {
		got := UpdateAuthorityWideningFrom(test.update, running, test.origin)
		if !slices.Equal(got, test.want) {
			t.Errorf("%s: widens %v, want %v", test.name, got, test.want)
		}
		if within := UpdateWithinGrantsFrom(test.update, running, test.origin); within != (len(test.want) == 0) {
			t.Errorf("%s: within grants = %t, want %t", test.name, within, len(test.want) == 0)
		}
	}
	// The strict check every other caller uses is unchanged.
	if UpdateWithinGrants(newer, running) {
		t.Error("the strict check accepted a contract the running version did not declare")
	}
	// A generation between declared ones, or one in a gap, is not newer.
	gapped := Installation{Manifest: Manifest{Resources: []string{"home-rails"},
		ResourceContracts: map[string][]string{"home-rails": {"home-rails.v1", "home-rails.v3"}}},
		GrantedPermissions: []Permission{PermissionTasksRun}}
	if got := UpdateAuthorityWideningFrom(next([]string{"home-rails"},
		map[string][]string{"home-rails": {"home-rails.v2", "home-rails.v3"}}), gapped, UpdateFromFirstParty); !slices.Equal(got,
		[]string{"resourceContracts"}) {
		t.Errorf("a generation below the highest widens %v, want resourceContracts", got)
	}
}

// contractGeneration reads names as the manifest validation does.
func TestContractGenerationReadsTheValidatedName(t *testing.T) {
	for contract, want := range map[string]struct {
		family     string
		generation int
		ok         bool
	}{
		"home-rails.v8":         {"home-rails", 8, true},
		"metadata-provider.v12": {"metadata-provider", 12, true},
		"home-rails.v0":         {"", 0, false},
		"home-rails.v08":        {"", 0, false},
		"home-rails":            {"", 0, false},
		"home-rails.vx":         {"", 0, false},
	} {
		family, generation, ok := contractGeneration(contract)
		if family != want.family || generation != want.generation || ok != want.ok {
			t.Errorf("%s = %q %d %t, want %+v", contract, family, generation, ok, want)
		}
	}
}
