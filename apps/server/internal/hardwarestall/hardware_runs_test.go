package hardwarestall

import "testing"

func TestHardwareRunsCountPerDevice(t *testing.T) {
	breaker := New(0)
	endFirst := breaker.BeginHardwareRun("a")
	endSecond := breaker.BeginHardwareRun("a")
	breaker.BeginHardwareRun("b")
	if got := breaker.HardwareRuns("a"); got != 2 {
		t.Fatalf("runs on a = %d; want 2", got)
	}
	endFirst()
	endFirst() // ending twice counts once
	if got := breaker.HardwareRuns("a"); got != 1 {
		t.Fatalf("runs on a after one end = %d; want 1", got)
	}
	endSecond()
	if got := breaker.HardwareRuns("a"); got != 0 {
		t.Fatalf("runs on a after both ended = %d; want 0", got)
	}
	if got := breaker.HardwareRunStarts("a"); got != 2 {
		t.Fatalf("run starts on a = %d; want 2 (ended runs still count)", got)
	}
	if got := breaker.HardwareRuns("b"); got != 1 {
		t.Fatalf("runs on b = %d; want 1", got)
	}
	var none *Breaker
	none.BeginHardwareRun("a")()
	if none.HardwareRuns("a") != 0 {
		t.Fatal("a nil breaker counted a run")
	}
}
