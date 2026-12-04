package extensionjobs_test

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/testsupport/storagetest"

	"github.com/Velvet-Project/velvet-server/internal/extensionjobs"
	"github.com/Velvet-Project/velvet-server/internal/extensions"
	"github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type extensionTaskRunnerStub struct {
	extensionID, taskName, subject, role string
	payload                              json.RawMessage
	calls                                int
	failFirst                            bool
}

func (runner *extensionTaskRunnerStub) RunExtensionTask(_ context.Context, extensionID, taskName string,
	payload json.RawMessage, subject, role string) (json.RawMessage, error) {
	runner.extensionID, runner.taskName, runner.payload = extensionID, taskName, append(json.RawMessage(nil), payload...)
	runner.subject, runner.role = subject, role
	runner.calls++
	if runner.failFirst && runner.calls == 1 {
		return nil, errors.New("temporary extension runtime restart")
	}
	return json.RawMessage(`{"processed":true}`), nil
}

func TestBrokerSubmitsBoundedIdempotentDurableExtensionTask(t *testing.T) {
	ctx := context.Background()
	database, err := storage.Open(ctx, storage.Config{DSN: storagetest.DSN(t)})
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	t.Cleanup(func() { _ = database.Close() })
	library, err := database.CreateLibrary(ctx, storage.CreateLibraryParams{Name: "People identification"})
	if err != nil {
		t.Fatalf("create library: %v", err)
	}
	service, err := jobs.New(database)
	if err != nil {
		t.Fatalf("create jobs service: %v", err)
	}
	runner := &extensionTaskRunnerStub{failFirst: true}
	service.SetExtensionTaskRunner(runner)
	t.Cleanup(func() { _ = service.Close() })
	broker, err := extensionjobs.NewBroker(service)
	if err != nil {
		t.Fatalf("create broker: %v", err)
	}
	mux := extensions.NewCapabilityMux()
	if err := mux.Register(extensions.BrokerJobSubmit, broker.Operations()...); err != nil {
		t.Fatalf("register broker: %v", err)
	}
	payload, _ := json.Marshal(map[string]any{"libraryId": library.ID, "taskName": "analyze-image",
		"idempotencyKey": "scan-image-1", "payload": map[string]any{"imageId": "image-1"}})
	first, err := mux.Do(ctx, "app.velvetproject.people-identification", "submit-1", extensions.BrokerJobSubmit,
		"submit-task", payload)
	if err != nil {
		t.Fatalf("submit extension task: %v", err)
	}
	second, err := mux.Do(ctx, "app.velvetproject.people-identification", "submit-2", extensions.BrokerJobSubmit,
		"submit-task", payload)
	if err != nil {
		t.Fatalf("reuse extension task: %v", err)
	}
	var firstResult, secondResult struct {
		JobID   string `json:"jobId"`
		Created bool   `json:"created"`
	}
	if json.Unmarshal(first, &firstResult) != nil || json.Unmarshal(second, &secondResult) != nil ||
		!firstResult.Created || secondResult.Created || firstResult.JobID != secondResult.JobID {
		t.Fatalf("durable idempotency response mismatch: first=%s second=%s", first, second)
	}
	deadline := time.Now().Add(2 * time.Second)
	var job storage.Job
	for time.Now().Before(deadline) {
		job, err = database.GetJob(ctx, library.ID, firstResult.JobID)
		if err == nil && job.Status == storage.JobSucceeded {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if err != nil || job.Status != storage.JobSucceeded || runner.extensionID != "app.velvetproject.people-identification" ||
		runner.taskName != "analyze-image" || runner.subject != "system:extension:app.velvetproject.people-identification" ||
		runner.role != "system" || runner.calls != 2 || job.Attempt != 2 || string(runner.payload) != `{"imageId":"image-1"}` {
		t.Fatalf("extension task did not execute through durable worker: job=%#v runner=%#v err=%v", job, runner, err)
	}
}

func TestBrokerRejectsMissingService(t *testing.T) {
	if _, err := extensionjobs.NewBroker(nil); err == nil {
		t.Fatal("broker unexpectedly accepted nil service")
	}
}
