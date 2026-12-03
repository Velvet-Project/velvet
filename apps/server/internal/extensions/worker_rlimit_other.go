//go:build !linux && !darwin

package extensions

// applyWorkerRlimits is a no-op where the confined workspace is unsupported
// and the worker refuses to run anyway.
func applyWorkerRlimits(WorkerLimits) error { return nil }
