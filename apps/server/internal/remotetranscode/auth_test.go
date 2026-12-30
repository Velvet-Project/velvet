package remotetranscode

import (
	"encoding/base64"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

const (
	testWorkerKeyA = "0123456789abcdef0123456789abcdef0123456789abcdef"
	testWorkerKeyB = "fedcba9876543210fedcba9876543210fedcba9876543210"
)

// Peers must be able to authenticate capability probes across protocol
// versions. Source reads use the same bodyless header format.
func TestBodylessRequestsKeepSigningFormat(t *testing.T) {
	key := []byte(testWorkerKeyA)
	now := time.Now()
	for _, tc := range []struct{ method, uri, direction string }{
		{http.MethodGet, "/v1/capabilities", DirServerToWorker},
		{http.MethodGet, "/v1/source/example", DirWorkerToServer},
		{http.MethodHead, "/v1/source/example", DirWorkerToServer},
	} {
		req := httptest.NewRequest(tc.method, tc.uri, nil)
		nonce, err := SignRequest(req, "gpu1", key, tc.direction, nil, now)
		if err != nil {
			t.Fatal(err)
		}
		const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
		text := fmt.Sprintf("velvet-remote-transcode-v1\ngpu1\n%s\n%s\n%s\n%d\n%s\n%s",
			tc.direction, tc.method, tc.uri, now.Unix(), nonce, emptySHA256)
		sig := base64.RawURLEncoding.EncodeToString(computeHMAC(key, text))
		want := fmt.Sprintf("Velvet-HMAC-SHA256 key=gpu1,ts=%d,nonce=%s,sig=%s", now.Unix(), nonce, sig)
		if req.Header.Get("Authorization") != want {
			t.Errorf("%s %s: changed bodyless signing format", tc.method, tc.uri)
		}
	}
}

// A signature proves the worker name it was made for, even where two names
// were given the same key.
func TestAuthSignatureBindsWorkerName(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	auth := NewAuthenticator(map[string][]byte{
		"gpu1": []byte(testWorkerKeyA),
		"gpu2": []byte(testWorkerKeyA),
	})
	auth.now = func() time.Time { return now }
	req := httptest.NewRequest(http.MethodGet, "http://server.example/v1/source/x", nil)
	if _, err := SignRequest(req, "gpu1", []byte(testWorkerKeyA), DirWorkerToServer, nil, now); err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", strings.Replace(req.Header.Get("Authorization"), "key=gpu1,", "key=gpu2,", 1))
	if worker, _, ok := auth.VerifyRequest(req, DirWorkerToServer, nil); ok {
		t.Fatalf("signature made for gpu1 verified as %q", worker)
	}
}

func TestAuthSignVerifyAndRejections(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	auth := NewAuthenticator(map[string][]byte{
		"gpu1": []byte(testWorkerKeyA),
	})
	auth.now = func() time.Time { return now }

	makeSigned := func(method, target string, body []byte, worker string, key []byte, dir string, at time.Time) (*http.Request, string) {
		t.Helper()
		req := httptest.NewRequest(method, target, strings.NewReader(string(body)))
		nonce, err := SignRequest(req, worker, key, dir, body, at)
		if err != nil {
			t.Fatalf("SignRequest: %v", err)
		}
		return req, nonce
	}

	// Valid round trip.
	body := []byte(`{"jobId":"abc"}`)
	req, nonce := makeSigned(http.MethodPost, "http://gpu1.example/v1/jobs?x=1", body, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now)
	worker, gotNonce, ok := auth.VerifyRequest(req, DirServerToWorker, body)
	if !ok || worker != "gpu1" || gotNonce != nonce {
		t.Fatalf("VerifyRequest = (%q, %q, %v), want (gpu1, %q, true)", worker, gotNonce, ok, nonce)
	}

	// Replayed nonce is rejected.
	if _, _, ok := auth.VerifyRequest(req, DirServerToWorker, body); ok {
		t.Fatal("replayed nonce was accepted")
	}

	// Wrong key.
	reqWrongKey, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu1", []byte(testWorkerKeyB), DirServerToWorker, now)
	if _, _, ok := auth.VerifyRequest(reqWrongKey, DirServerToWorker, nil); ok {
		t.Fatal("wrong key was accepted")
	}

	// Wrong worker name.
	reqWrongName, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu2", []byte(testWorkerKeyA), DirServerToWorker, now)
	if _, _, ok := auth.VerifyRequest(reqWrongName, DirServerToWorker, nil); ok {
		t.Fatal("unknown worker name was accepted")
	}

	// Wrong direction.
	reqWrongDir, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu1", []byte(testWorkerKeyA), DirWorkerToServer, now)
	if _, _, ok := auth.VerifyRequest(reqWrongDir, DirServerToWorker, nil); ok {
		t.Fatal("wrong direction was accepted")
	}

	// Tampered method.
	reqTamperedMethod, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now)
	reqTamperedMethod.Method = http.MethodPost
	if _, _, ok := auth.VerifyRequest(reqTamperedMethod, DirServerToWorker, nil); ok {
		t.Fatal("tampered method was accepted")
	}

	// Tampered URI.
	reqTamperedURI, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/source/aaa", nil, "gpu1", []byte(testWorkerKeyA), DirWorkerToServer, now)
	reqTamperedURI.URL.Path = "/v1/source/bbb"
	if _, _, ok := auth.VerifyRequest(reqTamperedURI, DirWorkerToServer, nil); ok {
		t.Fatal("tampered URI was accepted")
	}

	// Tampered query.
	reqTamperedQuery, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities?a=1", nil, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now)
	reqTamperedQuery.URL.RawQuery = "a=2"
	if _, _, ok := auth.VerifyRequest(reqTamperedQuery, DirServerToWorker, nil); ok {
		t.Fatal("tampered query was accepted")
	}

	// Tampered body.
	reqTamperedBody, _ := makeSigned(http.MethodPost, "http://gpu1.example/v1/jobs", body, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now)
	if _, _, ok := auth.VerifyRequest(reqTamperedBody, DirServerToWorker, []byte(`{"jobId":"xyz"}`)); ok {
		t.Fatal("tampered body was accepted")
	}

	// Stale and future timestamps beyond 120s.
	reqStale, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now.Add(-121*time.Second))
	if _, _, ok := auth.VerifyRequest(reqStale, DirServerToWorker, nil); ok {
		t.Fatal("stale timestamp was accepted")
	}
	reqFuture, _ := makeSigned(http.MethodGet, "http://gpu1.example/v1/capabilities", nil, "gpu1", []byte(testWorkerKeyA), DirServerToWorker, now.Add(121*time.Second))
	if _, _, ok := auth.VerifyRequest(reqFuture, DirServerToWorker, nil); ok {
		t.Fatal("future timestamp was accepted")
	}

	// Response proof good and bad.
	proof := ComputeProof([]byte(testWorkerKeyA), ProofWorkerResponse, nonce)
	if !VerifyProof(proof, []byte(testWorkerKeyA), ProofWorkerResponse, nonce) {
		t.Fatal("valid proof was rejected")
	}
	if VerifyProof(proof, []byte(testWorkerKeyB), ProofWorkerResponse, nonce) {
		t.Fatal("proof verified with wrong key")
	}
	if VerifyProof(proof, []byte(testWorkerKeyA), ProofServerResponse, nonce) {
		t.Fatal("proof verified with wrong response kind")
	}
	if VerifyProof(proof, []byte(testWorkerKeyA), ProofWorkerResponse, "different-nonce") {
		t.Fatal("proof verified with wrong nonce")
	}
	if VerifyProof("", []byte(testWorkerKeyA), ProofWorkerResponse, nonce) {
		t.Fatal("empty proof was accepted")
	}
}

func TestReplayCacheEvictsExpiredAndRejectsWhenFull(t *testing.T) {
	now := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	auth := NewAuthenticator(map[string][]byte{
		"gpu1": []byte(testWorkerKeyA),
		"gpu2": []byte(testWorkerKeyB),
	})
	auth.now = func() time.Time { return now }
	auth.replay["gpu1"] = newReplayCache(2, 5*time.Minute)
	auth.replay["gpu2"] = newReplayCache(2, 5*time.Minute)

	send := func(worker, key string) bool {
		req := httptest.NewRequest(http.MethodGet, "http://gpu1.example/v1/capabilities", nil)
		if _, err := SignRequest(req, worker, []byte(key), DirServerToWorker, nil, now); err != nil {
			t.Fatal(err)
		}
		_, _, ok := auth.VerifyRequest(req, DirServerToWorker, nil)
		return ok
	}

	if !send("gpu1", testWorkerKeyA) || !send("gpu1", testWorkerKeyA) {
		t.Fatal("first two distinct requests should pass")
	}
	// Cache is now full of unexpired entries: third must be rejected.
	if send("gpu1", testWorkerKeyA) {
		t.Fatal("request succeeded while replay cache was full of unexpired entries")
	}
	if !send("gpu2", testWorkerKeyB) {
		t.Error("one worker's full replay cache blocked another worker")
	}
	// Advance past replay TTL: expired entries are evicted on insert.
	now = now.Add(6 * time.Minute)
	if !send("gpu1", testWorkerKeyA) {
		t.Fatal("request after replay TTL should evict expired entries and pass")
	}
}
