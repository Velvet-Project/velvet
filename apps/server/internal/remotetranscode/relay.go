package remotetranscode

import (
	"context"
	"crypto/subtle"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

const (
	defaultRelayMaxResumes   = 3
	defaultRelayResumeWindow = 30 * time.Second
	defaultRelayRetryDelay   = 50 * time.Millisecond
	defaultRelayReadIdle     = 30 * time.Second
)

// Relay is the worker-local loopback HTTP server that FFmpeg reads from.
// It maps each active job's loopback URL to a signed upstream request against
// Velvet Server's source listener, verifies the server's Velvet-Proof, and
// resumes interrupted upstream reads without ever returning a truncated body.
type Relay struct {
	workerName string
	key        []byte
	serverURL  string
	client     *http.Client
	server     *http.Server
	listener   net.Listener
	done       chan struct{}

	mu   sync.RWMutex
	jobs map[string]relayJob

	maxResumes   int
	resumeWindow time.Duration
	retryDelay   time.Duration
	readIdle     time.Duration
	now          func() time.Time
}

type relayJob struct {
	token    string
	sourceID string
}

// StartRelay starts a loopback source relay listening on 127.0.0.1:0.
func StartRelay(workerName string, key []byte, serverURL, caFile string) (*Relay, error) {
	normalized, err := remotetranscodeconfig.NormalizeBaseURL("VELVET_TRANSCODE_WORKER_SERVER_URL", serverURL)
	if err != nil {
		return nil, err
	}
	tlsCfg, err := remotetranscodeconfig.ClientTLSConfig("VELVET_TRANSCODE_WORKER_CA_FILE", caFile)
	if err != nil {
		return nil, err
	}
	transport := &http.Transport{
		DialContext:           (&net.Dialer{Timeout: 3 * time.Second}).DialContext,
		TLSHandshakeTimeout:   5 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
		TLSClientConfig:       tlsCfg,
	}
	client := &http.Client{
		Transport: transport,
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return errors.New("redirects are not allowed")
		},
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return nil, fmt.Errorf("listen transcode worker source relay: %w", err)
	}
	relay := &Relay{
		workerName:   workerName,
		key:          append([]byte(nil), key...),
		serverURL:    normalized,
		client:       client,
		listener:     listener,
		done:         make(chan struct{}),
		jobs:         make(map[string]relayJob),
		maxResumes:   defaultRelayMaxResumes,
		resumeWindow: defaultRelayResumeWindow,
		retryDelay:   defaultRelayRetryDelay,
		readIdle:     defaultRelayReadIdle,
		now:          time.Now,
	}
	relay.server = &http.Server{
		Handler:           relay,
		ReadHeaderTimeout: 10 * time.Second,
		IdleTimeout:       2 * time.Minute,
	}
	go func() {
		defer close(relay.done)
		_ = relay.server.Serve(listener)
	}()
	return relay, nil
}

// Addr returns the relay's bound 127.0.0.1:<port> address.
func (relay *Relay) Addr() string {
	return relay.listener.Addr().String()
}

// Register binds a job to its source and returns its private loopback URL.
func (relay *Relay) Register(jobID, sourceID string) (string, error) {
	token, err := randomOpaqueID()
	if err != nil {
		return "", err
	}
	relay.mu.Lock()
	relay.jobs[jobID] = relayJob{token: token, sourceID: sourceID}
	relay.mu.Unlock()
	return "http://" + relay.Addr() + "/jobs/" + jobID + "/" + token + "/source", nil
}

// Unregister removes jobID so future requests for it return 404.
func (relay *Relay) Unregister(jobID string) {
	relay.mu.Lock()
	delete(relay.jobs, jobID)
	relay.mu.Unlock()
}

// Close shuts down the loopback relay and releases upstream connections.
func (relay *Relay) Close() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	err := relay.server.Shutdown(ctx)
	<-relay.done
	relay.client.CloseIdleConnections()
	return err
}

func (relay *Relay) clock() time.Time {
	if relay.now != nil {
		return relay.now()
	}
	return time.Now()
}

func (relay *Relay) ServeHTTP(writer http.ResponseWriter, request *http.Request) {
	if request.Method != http.MethodGet && request.Method != http.MethodHead {
		writer.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	rest, ok := strings.CutPrefix(request.URL.Path, "/jobs/")
	if !ok {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	path, ok := strings.CutSuffix(rest, "/source")
	jobID, token, found := strings.Cut(path, "/")
	if !ok || !found {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	relay.mu.RLock()
	job, active := relay.jobs[jobID]
	relay.mu.RUnlock()
	if !active || subtle.ConstantTimeCompare([]byte(token), []byte(job.token)) != 1 {
		writer.WriteHeader(http.StatusNotFound)
		return
	}
	sourceID := job.sourceID

	origRange := request.Header.Get("Range")
	origIfRange := request.Header.Get("If-Range")

	resp, err := relay.fetchUpstream(request.Context(), request.Method, sourceID, origRange, origIfRange)
	if err != nil {
		writer.WriteHeader(http.StatusBadGateway)
		return
	}
	defer func() {
		if resp != nil && resp.Body != nil {
			_ = resp.Body.Close()
		}
	}()

	for _, header := range []string{"Content-Length", "Content-Range", "Accept-Ranges", "Content-Type", "Last-Modified", "ETag"} {
		if value := resp.Header.Get(header); value != "" {
			writer.Header().Set(header, value)
		}
	}
	writer.WriteHeader(resp.StatusCode)

	if request.Method == http.MethodHead {
		return
	}
	if resp.StatusCode != http.StatusOK && resp.StatusCode != http.StatusPartialContent {
		_, _ = io.Copy(writer, resp.Body)
		return
	}

	var startOffset, endOffset, totalSize int64
	var hasEnd bool
	expectedBytes := int64(-1)
	if resp.StatusCode == http.StatusPartialContent {
		start, end, total, parsed := parseContentRange(resp.Header.Get("Content-Range"))
		if !parsed {
			panic(http.ErrAbortHandler)
		}
		startOffset, endOffset, totalSize, hasEnd = start, end, total, true
		expectedBytes = end - start + 1
	} else if resp.ContentLength >= 0 {
		startOffset = 0
		expectedBytes = resp.ContentLength
		if expectedBytes > 0 {
			endOffset = expectedBytes - 1
			hasEnd = true
			totalSize = expectedBytes
		}
	}

	if expectedBytes == 0 {
		return
	}

	resumeValidator := resp.Header.Get("ETag")
	if resumeValidator == "" || strings.HasPrefix(resumeValidator, "W/") {
		resumeValidator = resp.Header.Get("Last-Modified")
	}

	buffer := make([]byte, 32<<10)
	var copied int64
	resumes := 0
	var resumeDeadline time.Time
	currentBody := resp.Body
	resp.Body = nil
	defer func() {
		if currentBody != nil {
			_ = currentBody.Close()
		}
	}()

	for {
		n, readErr := currentBody.Read(buffer)
		if n > 0 {
			if _, writeErr := writer.Write(buffer[:n]); writeErr != nil {
				return
			}
			copied += int64(n)
		}
		if readErr == nil {
			continue
		}
		if errors.Is(readErr, io.EOF) {
			if expectedBytes < 0 || copied >= expectedBytes {
				return
			}
		}
		if request.Context().Err() != nil {
			return
		}
		_ = currentBody.Close()
		currentBody = nil

		// The resume budget is per burst of failures, not per response: FFmpeg
		// reads a whole film through one response, so a drop long after the
		// last burst ended starts a new budget instead of failing the stream.
		if now := relay.clock(); resumeDeadline.IsZero() || now.After(resumeDeadline) {
			resumeDeadline = now.Add(relay.resumeWindow)
			resumes = 0
		}

		resumed, nextBody := relay.resumeUpstream(
			request.Context(),
			sourceID,
			startOffset+copied,
			endOffset,
			totalSize,
			hasEnd,
			resumeValidator,
			&resumes,
			resumeDeadline,
		)
		if !resumed {
			// Abort the downstream response so FFmpeg never mistakes a
			// truncated upstream read for a clean EOF.
			panic(http.ErrAbortHandler)
		}
		currentBody = nextBody
	}
}

func (relay *Relay) resumeUpstream(ctx context.Context, sourceID string, from, end, total int64,
	hasEnd bool, ifRange string, resumes *int, deadline time.Time) (bool, io.ReadCloser) {
	rangeHeader := fmt.Sprintf("bytes=%d-", from)
	if hasEnd {
		rangeHeader = fmt.Sprintf("bytes=%d-%d", from, end)
	}
	for *resumes < relay.maxResumes && !relay.clock().After(deadline) {
		if ctx.Err() != nil {
			return false, nil
		}
		if *resumes > 0 && relay.retryDelay > 0 {
			timer := time.NewTimer(relay.retryDelay)
			select {
			case <-ctx.Done():
				timer.Stop()
				return false, nil
			case <-timer.C:
			}
		}
		*resumes++
		resp, err := relay.fetchUpstream(ctx, http.MethodGet, sourceID, rangeHeader, ifRange)
		if err != nil {
			continue
		}
		if resp.StatusCode != http.StatusPartialContent {
			_ = resp.Body.Close()
			continue
		}
		gotStart, gotEnd, gotTotal, ok := parseContentRange(resp.Header.Get("Content-Range"))
		if !ok || gotStart != from || (hasEnd && gotEnd != end) || (total > 0 && gotTotal != total) {
			_ = resp.Body.Close()
			continue
		}
		return true, resp.Body
	}
	return false, nil
}

func (relay *Relay) fetchUpstream(ctx context.Context, method, sourceID, rangeHeader, ifRange string) (*http.Response, error) {
	targetURL := relay.serverURL + "/v1/source/" + sourceID
	req, err := http.NewRequestWithContext(ctx, method, targetURL, nil)
	if err != nil {
		return nil, err
	}
	if rangeHeader != "" {
		req.Header.Set("Range", rangeHeader)
	}
	if ifRange != "" {
		req.Header.Set("If-Range", ifRange)
	}
	nonce, err := SignRequest(req, relay.workerName, relay.key, DirWorkerToServer, nil, relay.clock())
	if err != nil {
		return nil, err
	}
	upstreamCtx, cancel := context.WithCancel(req.Context())
	resp, err := relay.client.Do(req.WithContext(upstreamCtx))
	if err != nil {
		cancel()
		return nil, err
	}
	if !VerifyProof(resp.Header.Get(ProofHeader), relay.key, ProofServerResponse, nonce) {
		cancel()
		_ = resp.Body.Close()
		return nil, errors.New("server response proof verification failed")
	}
	resp.Body = &relayBody{ReadCloser: resp.Body, cancel: cancel, idle: relay.readIdle}
	return resp, nil
}

// relayBody times only upstream reads, excluding time waiting for FFmpeg to take the bytes.
type relayBody struct {
	io.ReadCloser
	cancel context.CancelFunc
	idle   time.Duration
}

func (body *relayBody) Read(buffer []byte) (int, error) {
	timer := time.AfterFunc(body.idle, body.cancel)
	defer timer.Stop()
	return body.ReadCloser.Read(buffer)
}

func (body *relayBody) Close() error {
	body.cancel()
	return body.ReadCloser.Close()
}

func parseContentRange(header string) (start, end, total int64, ok bool) {
	rest, found := strings.CutPrefix(strings.TrimSpace(header), "bytes ")
	if !found {
		return 0, 0, 0, false
	}
	span, totalText, found := strings.Cut(rest, "/")
	if !found {
		return 0, 0, 0, false
	}
	startText, endText, found := strings.Cut(span, "-")
	if !found {
		return 0, 0, 0, false
	}
	start, err1 := strconv.ParseInt(startText, 10, 64)
	end, err2 := strconv.ParseInt(endText, 10, 64)
	total, err3 := strconv.ParseInt(totalText, 10, 64)
	if err1 != nil || err2 != nil || err3 != nil || start < 0 || end < start || total <= end {
		return 0, 0, 0, false
	}
	return start, end, total, true
}
