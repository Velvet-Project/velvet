package sourceroot

import (
	"io"
	"os"
	"testing"
)

func TestScanReadAheadPreservesFilePosition(t *testing.T) {
	f, err := os.CreateTemp(t.TempDir(), "scan")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if _, err := f.WriteString("original"); err != nil {
		t.Fatal(err)
	}
	if _, err := f.Seek(2, io.SeekStart); err != nil {
		t.Fatal(err)
	}
	advise := ScanReadAhead(f)
	if advise == nil {
		t.Fatal("regular file refused read-ahead policy")
	}
	if err := advise(0, 8); err != nil {
		t.Fatal(err)
	}
	if b, err := io.ReadAll(f); err != nil || string(b) != "iginal" {
		t.Fatalf("position or file changed: %q, %v", b, err)
	}
}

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
