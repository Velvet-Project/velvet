package storage

import (
	"strings"
	"testing"
)

func TestProviderPortraitCursorRetainsCompleteEvidenceTieBreaker(t *testing.T) {
	t.Parallel()
	first := portraitCursor{UpdatedAt: "2026-08-17T12:00:00Z", ImageID: "image-1",
		PerformerID: "performer-1", Namespace: "provider-a", ExternalID: "portrait-1"}
	second := first
	second.Namespace = "provider-b"
	firstCursor, secondCursor := encodePortraitCursor(first), encodePortraitCursor(second)
	if firstCursor == secondCursor {
		t.Fatal("portrait cursor collapsed distinct provider evidence at the same image/performer boundary")
	}
	decoded, err := decodePortraitCursor(secondCursor)
	if err != nil || decoded != second {
		t.Fatalf("portrait cursor lost its total-order evidence key: %#v err=%v", decoded, err)
	}
	maximum := portraitCursor{UpdatedAt: "2026-08-17T12:00:00.999999999Z",
		ImageID: "11111111-1111-4111-8111-111111111111", PerformerID: "22222222-2222-4222-8222-222222222222",
		Namespace: strings.Repeat("n", 80), ExternalID: strings.Repeat("x", 191)}
	maximumCursor := encodePortraitCursor(maximum)
	if len(maximumCursor) <= 512 || len(maximumCursor) > 1024 {
		t.Fatalf("maximum valid portrait cursor length is outside the public envelope: %d", len(maximumCursor))
	}
	decoded, err = decodePortraitCursor(maximumCursor)
	if err != nil || decoded != maximum {
		t.Fatalf("maximum valid portrait cursor did not round trip: %#v err=%v", decoded, err)
	}
}
