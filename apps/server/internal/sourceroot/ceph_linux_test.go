package sourceroot

import "testing"

func TestCephHintSlots(t *testing.T) {
	for _, background := range []bool{true, false} {
		first := tryHintSlot(background)
		if first == nil {
			t.Fatal("first hint was refused")
		}
		if background && tryHintSlot(true) != nil {
			t.Fatal("speculation occupied the reserved slot")
		}
		second := tryHintSlot(false)
		if second == nil || tryHintSlot(false) != nil || tryHintSlot(true) != nil {
			t.Fatal("expected at most two hints with room for active playback")
		}
		<-second
		<-first
	}
}
