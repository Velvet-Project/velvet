package jobs

import (
	"context"
	"strings"
	"time"
)

func (service *Service) SetResourceReadings(readings []string) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.resourceReadings = append([]string(nil), readings...)
}

func (service *Service) ResourceReadings() []string {
	readings := service.sampledResourceReadings()
	// A wedged GPU decode reads as io stall time; say when hardware decoding
	// is paused because of one.
	if hardware, ok := service.generatedAssets.(interface{ HardwareDecodeStatus() string }); ok {
		if status := hardware.HardwareDecodeStatus(); status != "" {
			readings = append(readings, status)
		}
	}
	return readings
}

func (service *Service) sampledResourceReadings() []string {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	readings := append([]string(nil), service.resourceReadings...)
	if len(readings) == 0 {
		readings = append(readings, "Resource measurements have not been sampled by this worker yet.")
	}
	if service.verificationReading != nil {
		if detail := service.verificationReading(); detail != "" {
			return append(readings, detail)
		}
	}
	if service.scanActive != nil && service.scanActive() {
		readings = append(readings, "Library scan active; background generation follows resource admission.")
	}
	return readings
}

// SetVerificationReading adds aggregate scanner measurements to the
// existing admin diagnostics without exporting file or source identities.
func (service *Service) SetVerificationReading(reading func() string) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.verificationReading = reading
}

// SetScanActivity adds scan context to resource diagnostics without blocking workers.
func (service *Service) SetScanActivity(active func() bool) {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.scanActive = active
}

// SetBackgroundAdmission configures admission before the service is started.
// An empty reason admits work. Checks must be bounded and safe for concurrent use.
func (service *Service) SetBackgroundAdmission(check func(context.Context) string, interval time.Duration) {
	if interval <= 0 {
		interval = 2 * time.Second
	}
	service.mutex.Lock()
	defer service.mutex.Unlock()
	service.backgroundAdmission, service.admissionInterval = check, interval
}

// AwaitBackgroundAdmission holds background work that runs outside the job
// queue (named by work) until the resource admission admits it: memory,
// I/O or CPU pressure defers it like any background job. It reports false
// only when ctx ends first.
func (service *Service) AwaitBackgroundAdmission(ctx context.Context, work string) bool {
	return service.awaitBackgroundAdmission(ctx, "background:"+work, false)
}

func (service *Service) DeferralReason(jobID string) string {
	service.mutex.Lock()
	defer service.mutex.Unlock()
	return service.deferred[jobID]
}

func metadataRunsDuringDiskStall(reason string) bool {
	if strings.Contains(reason, "memory stall") || strings.Contains(reason, "working-set") {
		return false
	}
	return strings.Contains(reason, "io stall") || strings.Contains(reason, "cpu stall")
}

func (service *Service) awaitBackgroundAdmission(ctx context.Context, jobID string, metadataDuringDiskStall bool) bool {
	service.mutex.Lock()
	check, interval := service.backgroundAdmission, service.admissionInterval
	service.mutex.Unlock()
	if check == nil {
		return true
	}
	defer func() { service.mutex.Lock(); delete(service.deferred, jobID); service.mutex.Unlock() }()
	for {
		if ctx.Err() != nil {
			return false
		}
		reason := check(ctx)
		if metadataDuringDiskStall && metadataRunsDuringDiskStall(reason) {
			reason = ""
		}
		service.mutex.Lock()
		if service.deferred == nil {
			service.deferred = make(map[string]string)
		}
		service.deferred[jobID] = reason
		service.mutex.Unlock()
		if reason == "" {
			return true
		}
		timer := time.NewTimer(interval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return false
		case <-timer.C:
		}
	}
}
