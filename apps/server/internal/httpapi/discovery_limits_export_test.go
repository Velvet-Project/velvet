package httpapi

import "time"

// SetSearchLimitsForTest replaces the time limits of a handler's searches.
func (handler *Handler) SetSearchLimitsForTest(search, extras, policy time.Duration) {
	handler.searchLimits = searchTimeLimits{search: search, extras: extras, policy: policy}
}
