package remotetranscode

import (
	"context"
	"crypto/sha256"
	"fmt"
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

type workerDeadlineRecorder struct {
	*httptest.ResponseRecorder
	reads []time.Time
}

func (r *workerDeadlineRecorder) SetReadDeadline(deadline time.Time) error {
	r.reads = append(r.reads, deadline)
	return nil
}

func TestWorkerStopsUnusedRequestBodies(t *testing.T) {
	worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": []byte(testWorkerKeyA)})}
	handler := worker.Handler()
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodHead, "/healthz", http.StatusOK},
		{http.MethodGet, "/v1/capabilities", http.StatusUnauthorized},
		{http.MethodPost, "/v1/capabilities", http.StatusMethodNotAllowed},
		{http.MethodGet, "/v1/jobs", http.StatusMethodNotAllowed},
		{http.MethodPost, "/absent", http.StatusNotFound},
	} {
		t.Run(tc.method+" "+tc.path, func(t *testing.T) {
			for _, length := range []int64{0, 1, -1} {
				req := httptest.NewRequest(tc.method, tc.path, nil)
				if length != 0 {
					req.ContentLength = length
					req.Body = io.NopCloser(jobBodyReader(func([]byte) (int, error) {
						t.Fatal("handler read an unexpected body")
						return 0, io.EOF
					}))
					if length < 0 {
						req.TransferEncoding = []string{"chunked"}
					}
				}
				rec := &workerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
				handler.ServeHTTP(rec, req)
				resp := rec.Result()
				if resp.StatusCode != tc.status {
					t.Fatalf("length %d: got %d, want %d", length, resp.StatusCode, tc.status)
				}
				if length == 0 {
					if len(rec.reads) != 0 || resp.Header.Get("Connection") != "" {
						t.Error("bodyless request lost keep-alive")
					}
					continue
				}
				if resp.Header.Get("Connection") != "close" || len(rec.reads) != 1 ||
					rec.reads[0].IsZero() || rec.reads[0].After(time.Now()) {
					t.Errorf("length %d: expected immediate read cutoff and connection close", length)
				}
			}
		})
	}
}

func TestWorkerClearsReadLimitBeforeStreaming(t *testing.T) {
	key := []byte(testWorkerKeyA)
	worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": key})}
	server := worker.httpServer()
	if server.ReadTimeout <= 0 || server.ReadTimeout > jobRequestReadTimeout || server.WriteTimeout != 0 {
		t.Fatalf("unexpected worker timeouts: read %v, write %v", server.ReadTimeout, server.WriteTimeout)
	}

	// Incomplete job JSON exercises a full authenticated upload without running FFmpeg.
	req := httptest.NewRequest(http.MethodPost, "/v1/jobs", strings.NewReader("{}"))
	if _, err := SignRequest(req, "gpu1", key, DirServerToWorker, []byte("{}"), time.Now()); err != nil {
		t.Fatal(err)
	}
	rec := &workerDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	start := time.Now()
	server.Handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusBadRequest || rec.Header().Get(ProofHeader) == "" || rec.Header().Get("Connection") != "" {
		t.Fatalf("expected authenticated validation response with keep-alive, got %d", rec.Code)
	}
	if len(rec.reads) != 2 || !rec.reads[0].After(start) || !rec.reads[1].IsZero() {
		t.Errorf("expected upload deadline followed by a reset, got %v", rec.reads)
	}
}

func TestWorkerRejectsInvalidAuthorizationBeforeReadingJobBody(t *testing.T) {
	key := []byte(testWorkerKeyA)
	worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": key})}
	for _, name := range []string{"unknown worker", "expired timestamp", "future timestamp", "malformed nonce", "wrong key"} {
		t.Run(name, func(t *testing.T) {
			bodyRead := false
			request := httptest.NewRequest(http.MethodPost, "/v1/jobs", jobBodyReader(func([]byte) (int, error) {
				bodyRead = true
				return 0, io.EOF
			}))
			workerName, now := "gpu1", time.Now()
			signingKey := key
			switch name {
			case "wrong key":
				signingKey = []byte(testWorkerKeyB)
			case "unknown worker":
				workerName = "gpu2"
			case "expired timestamp":
				now = now.Add(-2 * maxClockSkew)
			case "future timestamp":
				now = now.Add(2 * maxClockSkew)
			}
			nonce, err := SignRequest(request, workerName, signingKey, DirServerToWorker, nil, now)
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

func TestWorkerRequiresSingleSignedJobDigestBeforeReading(t *testing.T) {
	key := []byte(testWorkerKeyA)
	body := []byte("{}")
	digest := fmt.Sprintf("%x", sha256.Sum256(body))
	field := ",sha256=" + digest
	for name, replacement := range map[string]string{
		"legacy":       "",
		"duplicate":    field + field,
		"short":        field[:len(field)-2],
		"not hex":      ",sha256=" + strings.Repeat("x", 64),
		"noncanonical": ",sha256=" + strings.ToUpper(digest),
		"changed":      ",sha256=" + strings.Repeat("0", 64),
		"extra header": field,
		"oversized":    field + strings.Repeat(" ", maxAuthorizationBytes),
	} {
		t.Run(name, func(t *testing.T) {
			worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": key})}
			request := httptest.NewRequest(http.MethodPost, "/v1/jobs", jobBodyReader(func([]byte) (int, error) {
				t.Fatal("read body before authenticating header")
				return 0, io.EOF
			}))
			if _, err := SignRequest(request, "gpu1", key, DirServerToWorker, body, time.Now()); err != nil {
				t.Fatal(err)
			}
			header := request.Header.Get("Authorization")
			if !strings.Contains(header, field) {
				t.Fatal("signed header lacks the job digest")
			}
			request.Header.Set("Authorization", strings.Replace(header, field, replacement, 1))
			if name == "extra header" {
				request.Header.Add("Authorization", header)
			}
			response := httptest.NewRecorder()
			worker.Handler().ServeHTTP(response, request)
			if response.Code != http.StatusUnauthorized || response.Header().Get(ProofHeader) != "" {
				t.Fatalf("status = %d, want 401 without proof", response.Code)
			}
		})
	}
}

func TestWorkerRechecksTimestampAfterReadingJob(t *testing.T) {
	key := []byte(testWorkerKeyA)
	now := time.Now().Truncate(time.Second)
	worker := &Worker{auth: NewAuthenticator(map[string][]byte{"gpu1": key})}
	worker.auth.now = func() time.Time { return now }
	bodyRead := false
	request := httptest.NewRequest(http.MethodPost, "/v1/jobs", jobBodyReader(func([]byte) (int, error) {
		bodyRead = true
		now = now.Add(time.Second)
		return 0, io.EOF
	}))
	if _, err := SignRequest(request, "gpu1", key, DirServerToWorker, nil, now.Add(-maxClockSkew)); err != nil {
		t.Fatal(err)
	}
	response := httptest.NewRecorder()
	worker.Handler().ServeHTTP(response, request)
	if !bodyRead || response.Code != http.StatusUnauthorized || response.Header().Get(ProofHeader) != "" {
		t.Fatalf("expired while reading: status = %d, want 401 without proof", response.Code)
	}
}

func TestWorkerBoundsAuthenticatedJobReads(t *testing.T) {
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
	var firstHeader http.Header
	for i := range slots {
		request := newRequest(jobBodyReader(func([]byte) (int, error) {
			started <- struct{}{}
			<-hold
			return 0, io.EOF
		}), nil)
		if i == 0 {
			firstHeader = request.Header.Clone()
		}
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
	// The first upload is still in flight. Its nonce must already be spent,
	// and a replay must fail authentication even when every slot is busy.
	request.Header = firstHeader
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if bodyRead || response.Code != http.StatusUnauthorized {
		t.Errorf("replayed upload: read body = %t, status = %d, want unread body and 401", bodyRead, response.Code)
	}

	close(release)
	release = nil
	for range slots {
		if status := <-statuses; status != http.StatusBadRequest {
			t.Fatalf("released request status = %d, want 400 for empty job JSON", status)
		}
	}

	response = httptest.NewRecorder()
	oversized := strings.Repeat(" ", MaxJobRequestBytes+1)
	handler.ServeHTTP(response, newRequest(strings.NewReader(oversized), []byte(oversized)))
	if response.Code != http.StatusBadRequest || response.Header().Get(ProofHeader) != "" ||
		!strings.Contains(response.Body.String(), "request body exceeds 1 MiB limit") {
		t.Fatalf("oversized job: status = %d, want size error with 400 and no proof", response.Code)
	}
	response = httptest.NewRecorder()
	handler.ServeHTTP(response, newRequest(strings.NewReader("{}"), []byte("modified body")))
	if response.Result().StatusCode != http.StatusUnauthorized || response.Header().Get(ProofHeader) != "" {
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
