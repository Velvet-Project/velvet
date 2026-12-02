package hardwarestall

import "sync"

// BeginHardwareRun counts a running hardware playback encode on device until
// end is called; a re-probe waits for the count to reach zero.
func (breaker *Breaker) BeginHardwareRun(device string) (end func()) {
	if breaker == nil || device == "" {
		return func() {}
	}
	breaker.mu.Lock()
	if breaker.runs == nil {
		breaker.runs = map[string]int{}
	}
	breaker.runs[device]++
	if breaker.runStarts == nil {
		breaker.runStarts = map[string]uint64{}
	}
	breaker.runStarts[device]++
	breaker.mu.Unlock()
	var once sync.Once
	return func() {
		once.Do(func() {
			breaker.mu.Lock()
			defer breaker.mu.Unlock()
			if breaker.runs[device]--; breaker.runs[device] <= 0 {
				delete(breaker.runs, device)
			}
		})
	}
}

// HardwareRuns is how many hardware playback encodes run on device now.
func (breaker *Breaker) HardwareRuns(device string) int {
	if breaker == nil {
		return 0
	}
	breaker.mu.Lock()
	defer breaker.mu.Unlock()
	return breaker.runs[device]
}

// HardwareRunStarts counts the hardware playback encodes ever begun on device,
// so a caller can tell whether one ran during an interval.
func (breaker *Breaker) HardwareRunStarts(device string) uint64 {
	if breaker == nil {
		return 0
	}
	breaker.mu.Lock()
	defer breaker.mu.Unlock()
	return breaker.runStarts[device]
}
