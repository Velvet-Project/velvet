package playback

import "testing"

func TestMasterPreparingWaitsForTheFirstProbeValidMaster(t *testing.T) {
	t.Parallel()
	if !MasterPreparing("pending", false) || !MasterPreparing("running", false) {
		t.Fatal("a session without a master is still preparing")
	}
	if MasterPreparing("running", true) || MasterPreparing("ready", true) || MasterPreparing("failed", false) {
		t.Fatal("a published or finished session is not preparing")
	}
}

func TestWatchMasterWakesOnNotifyAndForgetsReleasedWatches(t *testing.T) {
	t.Parallel()
	service := &DeliveryService{}
	first, releaseFirst := service.WatchMaster("s")
	second, releaseSecond := service.WatchMaster("s")
	if first != second {
		t.Fatal("two waiters of one session got different channels")
	}
	service.notifyMaster("other")
	select {
	case <-first:
		t.Fatal("another session's publication woke the waiter")
	default:
	}
	service.notifyMaster("s")
	<-first
	releaseFirst()
	releaseSecond()
	releaseSecond()
	// A watch after the publication waits for the next signal.
	later, releaseLater := service.WatchMaster("s")
	select {
	case <-later:
		t.Fatal("a later watch started closed")
	default:
	}
	releaseLater()
	if len(service.masterWatches.watches) != 0 {
		t.Fatalf("%d watches kept", len(service.masterWatches.watches))
	}
	// Nothing watches: a signal is a no-op.
	service.notifyMaster("s")
}
