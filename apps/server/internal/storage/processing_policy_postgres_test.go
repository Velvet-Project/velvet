package storage_test

import (
	"context"
	"errors"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// background-processing.v1 gains metadataLookupsPaused additively: a document
// written before it existed reads as lookups running, and the field survives
// a round trip beside the GPU/CPU pause.
func TestProcessingPolicyMetadataLookupsPauseOnPostgres(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	if claimed, err := database.ClaimServerSetting(ctx, "background-processing.v1", `{"paused":true,"mode":"low"}`); err != nil || !claimed {
		t.Fatalf("write an older document: %v %v", claimed, err)
	}
	policy, err := database.GetProcessingPolicy(ctx)
	if err != nil || policy != (storage.ProcessingPolicy{Paused: true, Mode: "low"}) {
		t.Fatalf("an older document = %#v, %v", policy, err)
	}
	want := storage.ProcessingPolicy{Mode: "high", MetadataLookupsPaused: true}
	if err := database.SetProcessingPolicy(ctx, want); err != nil {
		t.Fatal(err)
	}
	if policy, err = database.GetProcessingPolicy(ctx); err != nil || policy != want {
		t.Fatalf("round trip = %#v, %v; want %#v", policy, err, want)
	}
	summary, err := database.GetProcessingSummary(ctx)
	if err != nil || summary.ProcessingPolicy != want {
		t.Fatalf("summary policy = %#v, %v", summary.ProcessingPolicy, err)
	}
}

// Two writers of background-processing.v1 race: one pauses metadata lookups
// while the other, between the first one's read and write, changes the mode
// and the GPU/CPU pause. Neither change is lost.
func TestProcessingPolicyConcurrentUpdatesKeepEachOthersFieldsOnPostgres(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: isolatedPostgresDSN(t)})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = database.Close() })
	for _, start := range []bool{false, true} {
		if start {
			// Also when the document already exists.
			if err := database.SetProcessingPolicy(ctx, storage.ProcessingPolicy{Mode: "standard"}); err != nil {
				t.Fatal(err)
			}
		}
		interleaved := false
		reset := storage.SetProcessingPolicyBeforeWriteForTest(func() {
			if interleaved {
				return
			}
			interleaved = true
			if _, err := database.UpdateProcessingPolicy(ctx, func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
				policy.Mode, policy.Paused = "low", true
				return policy
			}); err != nil {
				t.Errorf("concurrent writer: %v", err)
			}
		})
		saved, err := database.UpdateProcessingPolicy(ctx, func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
			policy.MetadataLookupsPaused = true
			return policy
		})
		reset()
		want := storage.ProcessingPolicy{Mode: "low", Paused: true, MetadataLookupsPaused: true}
		if err != nil || saved != want || !interleaved {
			t.Fatalf("existing document %t: saved %#v, %v (interleaved %t); want %#v", start, saved, err, interleaved, want)
		}
		if stored, err := database.GetProcessingPolicy(ctx); err != nil || stored != want {
			t.Fatalf("existing document %t: stored %#v, %v; want %#v", start, stored, err, want)
		}
	}
	if _, err := database.UpdateProcessingPolicy(ctx, func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
		policy.Mode = "unbounded"
		return policy
	}); !errors.Is(err, storage.ErrProcessingPolicyInvalid) {
		t.Fatalf("an invalid mode = %v", err)
	}
}
