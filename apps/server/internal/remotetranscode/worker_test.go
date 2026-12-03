package remotetranscode

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

type jobBodyReader func([]byte) (int, error)

func (read jobBodyReader) Read(buffer []byte) (int, error) { return read(buffer) }

func TestWorkerRejectsInvalidAuthorizationBeforeReadingJobBody(t *testing.T) {
	key := []byte(testWorkerKeyA)
	worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": key})}
	for _, name := range []string{"unknown worker", "expired timestamp", "future timestamp", "malformed nonce"} {
		t.Run(name, func(t *testing.T) {
			bodyRead := false
			request := httptest.NewRequest(http.MethodPost, "/v1/jobs", jobBodyReader(func([]byte) (int, error) {
				bodyRead = true
				return 0, io.EOF
			}))
			workerName, now := "gpu1", time.Now()
			switch name {
			case "unknown worker":
				workerName = "gpu2"
			case "expired timestamp":
				now = now.Add(-2 * maxClockSkew)
			case "future timestamp":
				now = now.Add(2 * maxClockSkew)
			}
			nonce, err := SignRequest(request, workerName, key, DirServerToWorker, nil, now)
			if err != nil {
				t.Fatal(err)
			}
			if name == "malformed nonce" {
				header := request.Header.Get("Authorization")
				request.Header.Set("Authorization", strings.Replace(header, "nonce="+nonce, "nonce=invalid", 1))
			}
			response := httptest.NewRecorder()
			worker.Handler().ServeHTTP(response, request)
			if bodyRead || response.Result().StatusCode != http.StatusUnauthorized {
				t.Fatalf("read body = %t, status = %d, want unread body and 401", bodyRead, response.Result().StatusCode)
			}
		})
	}
}

func TestWorkerBoundsRequestsReadingBodiesBeforeAuthentication(t *testing.T) {
	const slots = 8
	key := []byte(testWorkerKeyA)
	worker := &Worker{
		cfg:  remotetranscodeconfig.WorkerConfig{Key: key},
		auth: NewAuthenticator(map[string][]byte{"gpu1": key}),
	}
	handler := worker.Handler()
	release := make(chan struct{})
	defer func() {
		if release != nil {
			close(release)
		}
	}()
	hold := release
	started := make(chan struct{}, slots)
	statuses := make(chan int, slots)
	newRequest := func(body io.Reader, signedBody []byte) *http.Request {
		t.Helper()
		request := httptest.NewRequest(http.MethodPost, "/v1/jobs", body)
		if _, err := SignRequest(request, "gpu1", key, DirServerToWorker, signedBody, time.Now()); err != nil {
			t.Fatal(err)
		}
		return request
	}
	for range slots {
		request := newRequest(jobBodyReader(func([]byte) (int, error) {
			started <- struct{}{}
			<-hold
			return 0, io.EOF
		}), nil)
		go func() {
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			statuses <- response.Result().StatusCode
		}()
	}
	for range slots {
		select {
		case <-started:
		case <-time.After(time.Second):
			t.Fatal("request failed to enter its body read")
		}
	}
	bodyRead := false
	request := newRequest(jobBodyReader(func([]byte) (int, error) {
		bodyRead = true
		return 0, io.EOF
	}), nil)
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if bodyRead || response.Result().StatusCode != http.StatusServiceUnavailable {
		t.Errorf("at capacity: read body = %t, status = %d, want unread body and 503", bodyRead, response.Result().StatusCode)
	}

	close(release)
	release = nil
	for range slots {
		if status := <-statuses; status != http.StatusBadRequest {
			t.Fatalf("released request status = %d, want 400 for empty job JSON", status)
		}
	}

	response = httptest.NewRecorder()
	handler.ServeHTTP(response, newRequest(strings.NewReader("{}"), []byte("modified body")))
	if response.Result().StatusCode != http.StatusUnauthorized {
		t.Fatalf("after release: status = %d, want 401 for mismatched body signature", response.Result().StatusCode)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, newRequest(strings.NewReader("{}"), []byte("{}")))
	if response.Result().StatusCode != http.StatusBadRequest || response.Header().Get(ProofHeader) == "" {
		t.Fatalf("after release: status = %d, want authenticated 400 for incomplete job JSON", response.Result().StatusCode)
	}
}

func TestCanceledRemoteJobCannotReportSuccessfulExit(t *testing.T) {
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	timedOut, stop := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer stop()
	for _, tc := range []struct {
		name string
		ctx  context.Context
	}{
		{name: "shutdown", ctx: canceled},
		{name: "timeout", ctx: timedOut},
	} {
		t.Run(tc.name, func(t *testing.T) {
			exit := buildExitPayload(tc.ctx, nil, nil)
			if exit.ExitCode == 0 || exit.Error != "job canceled" {
				t.Fatalf("FFmpeg succeeded but the job context ended: got %+v, want a job canceled error", exit)
			}
		})
	}
}
