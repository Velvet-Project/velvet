package httpapi_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/httpapi"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

func TestExtensionJobResultsAreAdminOnlyAndOwnerScoped(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	request := json.RawMessage(`{"extensionId":"app.velvetproject.people-identification","taskName":"analyze-image","payload":{},"actorSubject":"system","actorRole":"system"}`)
	job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeExtensionTask, OwnerExtensionID: "app.velvetproject.people-identification",
		IdempotencyKey: "private-biometric-job", MaxAttempts: 1, ProgressTotal: 1, RequestJSON: request})
	if err != nil {
		t.Fatalf("create extension task: %v", err)
	}
	if _, err := database.ClaimJob(ctx, job.ID, "worker", time.Minute); err != nil {
		t.Fatalf("claim extension task: %v", err)
	}
	if _, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{WorkerID: "worker",
		Status: storage.JobSucceeded, Result: json.RawMessage(`{"performerCandidates":["private-person"]}`)}); err != nil {
		t.Fatalf("finish extension task: %v", err)
	}
	failedJob, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeExtensionTask, OwnerExtensionID: "app.velvetproject.people-identification",
		IdempotencyKey: "failed-private-biometric-job", MaxAttempts: 1, ProgressTotal: 1, RequestJSON: request})
	if err != nil {
		t.Fatalf("create failed extension task: %v", err)
	}
	if _, err := database.ClaimJob(ctx, failedJob.ID, "worker", time.Minute); err != nil {
		t.Fatalf("claim failed extension task: %v", err)
	}
	if _, err := database.FinishJob(ctx, failedJob.ID, storage.FinishJobParams{WorkerID: "worker",
		Status: storage.JobFailed, Error: storage.JobError{Code: "inference_failed", Message: "safe failure"}}); err != nil {
		t.Fatalf("fail extension task: %v", err)
	}
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = service.Close() })
	userHandler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "catalog-user", Roles: []string{"user"}}},
		Jobs:       service,
		JobRecords: database,
	})
	listed := performJSONRequest(t, userHandler.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?limit=20", nil, http.StatusOK)
	if len(listed["items"].([]any)) != 0 {
		t.Fatalf("catalog reader received private extension jobs: %#v", listed)
	}
	performJSONRequest(t, userHandler.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs/"+job.ID, nil, http.StatusForbidden)

	adminHandler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "admin", Roles: []string{"admin"}}},
		Audit:      database,
		Jobs:       service,
		JobRecords: database,
	})
	adminList := performJSONRequest(t, adminHandler.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?type=extension_task&extensionId=app.velvetproject.people-identification&limit=20",
		nil, http.StatusOK)
	items := adminList["items"].([]any)
	if len(items) != 2 || items[0].(map[string]any)["extensionId"] != "app.velvetproject.people-identification" {
		t.Fatalf("owner-scoped extension jobs were not returned: %#v", adminList)
	}
	retried := performJSONRequest(t, adminHandler.Routes(), http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/jobs/"+failedJob.ID+"/retry",
		map[string]any{"idempotencyKey": "manual-retry-1"}, http.StatusAccepted)
	if retried["extensionId"] != "app.velvetproject.people-identification" || retried["parentJobId"] != failedJob.ID {
		t.Fatalf("manual retry lost extension ownership or lineage: %#v", retried)
	}
}

func TestDurableJobPollingAndReconnectableEventsPublicSeam(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create HTTP job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "job-admin", Roles: []string{"admin"}}},
		Audit:      database,
		Jobs:       service,
		JobRecords: database,
	})
	routes := handler.Routes()

	started := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/jobs/synthetic-media",
		map[string]any{"idempotencyKey": "http-request-1"}, http.StatusAccepted)
	jobID := started["id"].(string)
	replayed := performJSONRequest(t, routes, http.MethodPost,
		"/api/v1/libraries/"+library.ID+"/jobs/synthetic-media",
		map[string]any{"idempotencyKey": "http-request-1"}, http.StatusOK)
	if replayed["id"] != jobID {
		t.Fatalf("idempotent HTTP start created a different job: %#v", replayed)
	}

	var terminal map[string]any
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		terminal = performJSONRequest(t, routes, http.MethodGet,
			"/api/v1/libraries/"+library.ID+"/jobs/"+jobID, nil, http.StatusOK)
		if terminal["status"] == "succeeded" {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if terminal["status"] != "succeeded" || terminal["result"].(map[string]any)["synthetic"] != true ||
		len(terminal["subtasks"].([]any)) != 2 {
		t.Fatalf("polling lost synthetic terminal result: %#v", terminal)
	}
	events := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs/"+jobID+"/events?after=0&limit=50", nil, http.StatusOK)
	items := events["items"].([]any)
	if len(items) < 4 || items[len(items)-1].(map[string]any)["status"] != "succeeded" {
		t.Fatalf("event seam lost terminal result: %#v", events)
	}
	terminalSequence := int64(items[len(items)-1].(map[string]any)["sequence"].(float64))
	reconnected := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs/"+jobID+"/events?after="+
			fmtInt(terminalSequence-1)+"&limit=50", nil, http.StatusOK)
	if reconnectItems := reconnected["items"].([]any); len(reconnectItems) != 1 ||
		reconnectItems[0].(map[string]any)["status"] != terminal["status"] {
		t.Fatalf("reconnect did not return exactly one terminal outcome: %#v", reconnected)
	}
	listed := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?type=synthetic_media&limit=20", nil, http.StatusOK)
	if len(listed["items"].([]any)) != 1 {
		t.Fatalf("job list omitted synthetic result: %#v", listed)
	}
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?limit=51", nil, http.StatusBadRequest)
	performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?cursor=bad", nil, http.StatusBadRequest)
}

func TestServerAdministratorDeviceCanReadOperationalActivity(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create HTTP job service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{
			Kind: httpapi.PrincipalDeviceToken, Subject: "local-web", Scopes: []string{"server:admin"},
		}},
		Jobs:       service,
		JobRecords: database,
	})

	response := performJSONRequest(t, handler.Routes(), http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs?limit=20", nil, http.StatusOK)
	if len(response["items"].([]any)) != 0 {
		t.Fatalf("expected an empty activity list: %#v", response)
	}
}

func TestDurableJobCancellationIsAcknowledgedThroughPublicSeam(t *testing.T) {
	database, library, _ := createHTTPCatalogFixture(t)
	ctx := context.Background()
	job, _, err := database.CreateJob(ctx, storage.CreateJobParams{LibraryID: library.ID,
		Type: storage.JobTypeSyntheticMedia, IdempotencyKey: "cancel-http", MaxAttempts: 2, ProgressTotal: 1})
	if err != nil {
		t.Fatalf("create cancelable HTTP job: %v", err)
	}
	if _, err := database.ClaimJob(ctx, job.ID, "external-worker", time.Minute); err != nil {
		t.Fatalf("claim cancelable HTTP job: %v", err)
	}
	service, err := jobservice.New(database)
	if err != nil {
		t.Fatalf("create cancellation service: %v", err)
	}
	t.Cleanup(func() { _ = service.Close() })
	handler := httpapi.NewTestHandler(t, httpapi.Dependencies{
		Identity: identityResolverStub{principal: httpapi.Principal{Kind: httpapi.PrincipalOIDCUser,
			Subject: "job-admin", Roles: []string{"admin"}}},
		Audit:      database,
		Jobs:       service,
		JobRecords: database,
	})
	routes := handler.Routes()
	cancelling := performJSONRequest(t, routes, http.MethodDelete,
		"/api/v1/libraries/"+library.ID+"/jobs/"+job.ID, nil, http.StatusAccepted)
	if cancelling["status"] != "cancelling" || cancelling["cancellationRequestedAt"] == nil {
		t.Fatalf("cancellation request was not acknowledged: %#v", cancelling)
	}
	if _, err := database.FinishJob(ctx, job.ID, storage.FinishJobParams{WorkerID: "external-worker",
		Status: storage.JobCancelled}); err != nil {
		t.Fatalf("worker acknowledge cancellation: %v", err)
	}
	polled := performJSONRequest(t, routes, http.MethodGet,
		"/api/v1/libraries/"+library.ID+"/jobs/"+job.ID, nil, http.StatusOK)
	if polled["status"] != "cancelled" {
		t.Fatalf("polling did not observe acknowledged cancellation: %#v", polled)
	}
}

func fmtInt(value int64) string {
	return strconv.FormatInt(value, 10)
}
