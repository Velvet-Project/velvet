package application

import (
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/config"
)

func TestPlaybackCopySlotsReachDelivery(t *testing.T) {
	t.Setenv("VELVET_PLAYBACK_COPY_SLOTS", "3")
	cfg, err := config.Load()
	if err != nil {
		t.Fatal(err)
	}
	delivery := playbackDeliveryConfig(cfg)
	if delivery.CopySlots != 3 || delivery.Concurrency != 0 {
		t.Fatalf("copy slots = %d, encoder override = %d, want 3 and 0", delivery.CopySlots, delivery.Concurrency)
	}
}
