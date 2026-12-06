package remotetranscode

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sync/atomic"
	"testing"
	"time"
)

func TestJobFeatures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		arguments []string
		want      []string
	}{
		{[]string{"-i", "in", "-map", "0:v:0"}, nil},
		{[]string{"-i", "in", "-map", "0:v:0", "-map", "0:a:0"}, nil},
		{[]string{"-i", "in", "-map", "0:v:0", "-map", "0:a:2"}, []string{FeatureAudioStream}},
		{[]string{"-map"}, nil},
	} {
		if got := JobFeatures(tc.arguments); !slices.Equal(got, tc.want) {
			t.Errorf("JobFeatures(%q) = %q, want %q", tc.arguments, got, tc.want)
		}
	}
}

// TestPoolKeepsWorkersWithoutFeatures: a worker that reports no features (an
// older release) is still accepted and gets default-track jobs; a job that maps
// another audio stream skips it.
func TestPoolKeepsWorkersWithoutFeatures(t *testing.T) {
	var oldJobs atomic.Int32
	var oldArguments atomic.Value
	_, oldEndpoint := newPoolTestWorker(t, "old1", testWorkerKeyA, func(w http.ResponseWriter, r *http.Request) {
		oldJobs.Add(1)
		var request JobRequest
		_ = json.NewDecoder(r.Body).Decode(&request)
		oldArguments.Store(request.Arguments)
		_ = WriteExitFrame(w, ExitPayload{})
	})
	newWorker, newEndpoint := newPoolTestWorker(t, "new1", testWorkerKeyB, func(w http.ResponseWriter, r *http.Request) {
		_ = WriteExitFrame(w, ExitPayload{})
	})
	newWorker.mu.Lock()
	newWorker.caps.Features = WorkerFeatures
	newWorker.mu.Unlock()
	pool := newTestJobPool(t, oldEndpoint, newEndpoint)

	if !pool.Supports("old1") || pool.Supports("old1", FeatureAudioStream) || !pool.Supports("new1", FeatureAudioStream) {
		t.Fatal("feature support does not follow the reported features")
	}
	if name, _, ok := pool.SoftwareWorker(nil, "new1"); !ok || name != "old1" {
		t.Fatalf("default-track software job: worker %q, %v; want old1", name, ok)
	}
	if name, _, ok := pool.SoftwareWorker([]string{FeatureAudioStream}); !ok || name != "new1" {
		t.Fatalf("non-default-track software job: worker %q, %v; want new1", name, ok)
	}
	if _, _, ok := pool.SoftwareWorker([]string{FeatureAudioStream}, "new1"); ok {
		t.Fatal("non-default-track software job was offered a worker without the feature")
	}
	if supported, remote := pool.SelectorSupports("remote:old1:/dev/dri/renderD128", FeatureAudioStream); supported || !remote {
		t.Fatalf("old worker selector = supported %v, remote %v", supported, remote)
	}
	if _, remote := pool.SelectorSupports("/dev/dri/renderD128", FeatureAudioStream); remote {
		t.Fatal("a local selector was taken as remote")
	}

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	job := newTestPoolJob(t, "old1")
	job.Arguments = []string{"-i", "in", "-map", "0:v:0", "-map", "0:a:1"}
	if _, err := pool.Start(ctx, job); !errors.Is(err, ErrUnavailable) {
		t.Fatalf("non-default-track job on old worker = %v, want ErrUnavailable", err)
	}
	if oldJobs.Load() != 0 {
		t.Fatal("non-default-track job reached the old worker")
	}
	job.Arguments = []string{"-i", "in", "-map", "0:v:0", "-map", "0:a:0"}
	command, err := pool.Start(ctx, job)
	if err != nil {
		t.Fatalf("default-track job on old worker: %v", err)
	}
	if err, _ := command.Wait(ctx); err != nil {
		t.Fatalf("default-track job on old worker: %v", err)
	}
	if got, _ := oldArguments.Load().([]string); !slices.Contains(got, "0:a:0") {
		t.Fatalf("old worker got arguments %q", got)
	}
}

// TestWorkerReportsFeatures: this build's worker reports its features.
func TestWorkerReportsFeatures(t *testing.T) {
	t.Parallel()
	if !slices.Contains(WorkerFeatures, FeatureAudioStream) {
		t.Fatalf("WorkerFeatures = %q", WorkerFeatures)
	}
}

// TestPoolAcceptsProtocol3Workers: an unreleased build reports protocol 3 and no
// features but maps any audio stream, so it is kept with FeatureAudioStream.
func TestPoolAcceptsProtocol3Workers(t *testing.T) {
	worker, endpoint := newPoolTestWorker(t, "dev1", testWorkerKeyA, nil)
	worker.mu.Lock()
	worker.caps.Protocol = audioStreamProtocol
	worker.mu.Unlock()
	pool := newTestJobPool(t, endpoint)

	if !pool.Supports("dev1", FeatureAudioStream) {
		t.Fatal("protocol 3 worker lacks the audio-stream feature")
	}
	if name, _, ok := pool.SoftwareWorker([]string{FeatureAudioStream}); !ok || name != "dev1" {
		t.Fatalf("non-default-track software job: worker %q, %v; want dev1", name, ok)
	}

	worker.mu.Lock()
	worker.caps.Protocol = audioStreamProtocol + 1
	worker.mu.Unlock()
	pool.PollOnce(t.Context())
	if _, _, ok := pool.SoftwareWorker(nil); ok {
		t.Fatal("protocol 4 worker was accepted")
	}
}
