package playback

import (
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestInteractiveCopyLimit(t *testing.T) {
	for _, tc := range []struct{ concurrency, override, encoders, copies int }{
		{0, 0, 2, 2}, // Default.
		{0, 2, 2, 2},
		{0, 3, 2, 3},
		{5, 0, 5, 5}, // Existing callers without an override.
		{5, 3, 5, 3},
	} {
		service, err := NewDeliveryService(&deliveryRepositoryStub{}, DeliveryConfig{
			FFmpegPath: "ffmpeg", PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(),
			Concurrency: tc.concurrency, CopySlots: tc.override,
		})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = service.Close() })
		if cap(service.remuxers) != tc.copies || cap(service.encoders) != tc.encoders || cap(service.downloadEncoders) != max(1, tc.encoders/2) {
			t.Fatalf("config %+v: copies %d, encoders %d, downloads %d", tc, cap(service.remuxers), cap(service.encoders), cap(service.downloadEncoders))
		}
	}
}

func TestInteractiveCopyLimitRejectsInvalidOverride(t *testing.T) {
	for _, slots := range []int{-1, 1, 4} {
		service, err := NewDeliveryService(&deliveryRepositoryStub{}, DeliveryConfig{
			FFmpegPath: "ffmpeg", PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(), CopySlots: slots,
		})
		if err == nil {
			_ = service.Close()
			t.Fatalf("accepted %d copy slots", slots)
		}
	}
}

func TestInteractiveCopyQueueReusesReleasedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		service, err := NewDeliveryService(&deliveryRepositoryStub{}, DeliveryConfig{
			FFmpegPath: "ffmpeg", PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(), CopySlots: 3,
		})
		if err != nil {
			t.Fatal(err)
		}
		defer service.Close()
		var holders [3]*encoderSlot
		for i := range holders {
			holders[i] = newEncoderSlot(service.remuxers, "copy", true)
			if err := holders[i].acquire(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		next := newEncoderSlot(service.remuxers, "queued", true)
		if err := next.acquire(t.Context()); !errors.Is(err, ErrEncoderSlotsBusy) {
			t.Fatalf("fourth copy got %v, want busy", err)
		}
		holders[0].release()
		if err := next.acquire(t.Context()); err != nil {
			t.Fatal(err)
		}
		next.release()
		for _, holder := range holders {
			holder.release()
		}
		if len(service.remuxers) != 0 {
			t.Fatal("leaked a copy slot")
		}
	})
}

// Use a real-time input so the first two copies are still publishing when the
// third viewer joins. Without a source digest each session has its own producer.
func TestThirdCopyStartsWhileTwoCopiesRun(t *testing.T) {
	fixture := newEncodeFixture(t, 60)
	repository := perSessionVODRepository{codes: &sync.Map{}, vodRepository: &vodRepository{
		resources: map[string]map[string]storage.CreatePlaybackResourceParams{},
		published: make(chan string, 64), done: make(chan string, 8), failures: make(chan string, 8),
	}}
	repository.work = storage.PlaybackSessionWork{
		Session: storage.PlaybackSession{Intent: "direct", Executor: "none", SceneID: "copy", EditionID: "edition", Purpose: storage.PlaybackPurposeStream,
			StreamPlanJSON: `{"intent":"direct","video":{"action":"copy","sourceCodec":"h264","outputCodec":"h264"},"audio":{"action":"omit"},"subtitle":{"action":"omit"},"expectedDurationMs":60000}`},
		Locations: []storage.PlaybackLocation{{SourceRoot: fixture.source, RelativePath: "fixture.mp4"}},
	}
	service, err := NewDeliveryService(repository, DeliveryConfig{
		FFmpegPath: fixture.hardwareWrapper(t, "exit 1"), FFprobePath: fixture.ffprobe,
		RuntimeRoot: t.TempDir(), PersistentRoot: t.TempDir(), Demand: NewDemandTracker(), CopySlots: 3,
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	start := func(ids ...string) {
		t.Helper()
		for _, id := range ids {
			if err := service.Start(t.Context(), id); err != nil {
				t.Fatal(err)
			}
		}
		deadline := time.After(25 * time.Second)
		for _, id := range ids {
			for len(repository.byKind(id, "segment")) == 0 {
				select {
				case <-repository.published:
				case failed := <-repository.failures:
					t.Fatalf("copy %s failed", failed)
				case done := <-repository.done:
					t.Fatalf("%s finished before %s opened", done, id)
				case <-deadline:
					t.Fatalf("copy %s still waiting", id)
				}
			}
		}
	}
	start("first", "second")
	start("third")
	if len(service.remuxers) != 3 || len(service.encoders) != 0 {
		t.Fatalf("active copies %d, encodes %d", len(service.remuxers), len(service.encoders))
	}
}
