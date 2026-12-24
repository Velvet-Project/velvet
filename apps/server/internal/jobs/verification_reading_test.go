package jobs

import (
	"slices"
	"testing"
)

func TestVerificationReadingWithoutPSI(t *testing.T) {
	s := &Service{}
	s.SetResourceReadings([]string{"io stall time: unavailable"})
	detail := "Ceph verification (slow storage reads)"
	s.SetVerificationReading(func() string { return detail })
	if !slices.Equal(s.ResourceReadings(), []string{"io stall time: unavailable", detail}) {
		t.Fatal(s.ResourceReadings())
	}
	detail = ""
	if !slices.Equal(s.ResourceReadings(), []string{"io stall time: unavailable"}) {
		t.Fatal("stale verification reading")
	}
}
