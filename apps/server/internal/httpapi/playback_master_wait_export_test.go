package httpapi

import "time"

// SetPlaybackMasterWaitForTest changes the wait=1 hold and returns a restore.
func SetPlaybackMasterWaitForTest(wait time.Duration) func() {
	previous := playbackMasterWait
	playbackMasterWait = wait
	return func() { playbackMasterWait = previous }
}
