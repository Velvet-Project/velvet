package storage

import (
	"os"
	"path/filepath"
	"regexp"
	"testing"
)

// A storage test that waits for another transaction waits on what it waits for (a channel, a hook,
// the test context), not a wall-clock deadline: storage tests run in parallel, and under that load a
// deadline races. These files predate the rule; their counts may only fall.
var wallClockDeadlineBudget = map[string]int{
	"content_category_round2_internal_test.go":          1,
	"performer_identity_concurrency_internal_test.go":   1,
	"performer_identity_maintenance_internal_test.go":   2,
	"performer_identity_merge_steps_internal_test.go":   1,
	"performer_identity_queue_internal_test.go":         1,
	"performer_identity_queue_test.go":                  1,
	"regeneration_lock_order_test.go":                   2,
	"scene_link_provenance_contention_internal_test.go": 1,
	"studio_content_category_internal_test.go":          2,
	"timed_actions_test.go":                             1,
}

var wallClockDeadline = regexp.MustCompile(`[Dd]eadline\s*:?=\s*time\.Now\(\)\.Add\(`)

func TestStorageTestsAddNoWallClockDeadlines(t *testing.T) {
	t.Parallel()
	files, err := filepath.Glob("*_test.go")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, file := range files {
		source, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		count, budget := len(wallClockDeadline.FindAll(source, -1)), wallClockDeadlineBudget[file]
		seen[file] = true
		switch {
		case count > budget:
			t.Errorf("%s: %d wall-clock deadline(s), budget %d; wait on a channel, hook or the test context", file, count, budget)
		case count < budget:
			t.Errorf("%s: %d wall-clock deadline(s); lower its budget to %d", file, count, count)
		}
	}
	for file := range wallClockDeadlineBudget {
		if !seen[file] {
			t.Errorf("%s is gone; drop its budget", file)
		}
	}
}
