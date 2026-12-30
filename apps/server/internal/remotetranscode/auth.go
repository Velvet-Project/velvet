// Package remotetranscode implements the server-side pool, source server and
// worker-side runtime for offloading playback FFmpeg transcodes over HTTP(S).
package remotetranscode

import (
	"container/list"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/remotedevice"
	"github.com/Velvet-Project/velvet-server/internal/remotetranscodeconfig"
)

const (
	// Keep the signing format stable so peers can authenticate before checking compatibility.
	authVersion = "velvet-remote-transcode-v1"
	authScheme  = "Velvet-HMAC-SHA256"

	// ProofHeader carries the responder's HMAC proof bound to the request nonce.
	ProofHeader = "Velvet-Proof"

	// Request signing directions.
	DirServerToWorker = "server-to-worker"
	DirWorkerToServer = "worker-to-server"

	// Response proof kinds.
	ProofWorkerResponse = "worker-response"
	ProofServerResponse = "server-response"

	// MinKeyLength is the minimum accepted pre-shared key length.
	MinKeyLength = remotetranscodeconfig.MinKeyLength

	maxClockSkew          = 120 * time.Second
	replayTTL             = 5 * time.Minute
	defaultReplayCapacity = 100_000
	nonceBytes            = 16
	// A signed job header is under 256 bytes even with the longest worker
	// name. Bound parsing before taking a body-read slot.
	maxAuthorizationBytes = 512
)

// canonicalRequestText is what a request signature covers. The worker name is
// part of it, so a signature proves the name it claims and not only a key.
func canonicalRequestText(worker, direction, method, requestURI, ts, nonce string, digest [sha256.Size]byte) string {
	return strings.Join([]string{
		authVersion,
		worker,
		direction,
		method,
		requestURI,
		ts,
		nonce,
		hex.EncodeToString(digest[:]),
	}, "\n")
}

func computeHMAC(key []byte, message string) []byte {
	mac := hmac.New(sha256.New, key)
	_, _ = mac.Write([]byte(message))
	return mac.Sum(nil)
}

// SignRequest attaches an HMAC-SHA256 Authorization header to request and
// returns the generated nonce so the caller can verify the response proof.
func SignRequest(request *http.Request, worker string, key []byte, direction string, body []byte, now time.Time) (string, error) {
	if !remotedevice.ValidWorkerName(worker) {
		return "", errors.New("invalid remote transcode worker name")
	}
	if len(key) < MinKeyLength {
		return "", errors.New("remote transcode key is too short")
	}
	var rawNonce [nonceBytes]byte
	if _, err := rand.Read(rawNonce[:]); err != nil {
		return "", fmt.Errorf("generate request nonce: %w", err)
	}
	nonce := base64.RawURLEncoding.EncodeToString(rawNonce[:])
	ts := strconv.FormatInt(now.Unix(), 10)
	digest := sha256.Sum256(body)
	text := canonicalRequestText(worker, direction, request.Method, request.URL.RequestURI(), ts, nonce, digest)
	sig := base64.RawURLEncoding.EncodeToString(computeHMAC(key, text))
	// Only job submissions carry a body. Keep capability probes compatible so
	// the pool can report a version mismatch before sending any jobs.
	var bodyField string
	if request.Method == http.MethodPost {
		bodyField = ",sha256=" + hex.EncodeToString(digest[:])
	}
	request.Header.Set("Authorization", fmt.Sprintf("%s key=%s,ts=%s,nonce=%s%s,sig=%s",
		authScheme, worker, ts, nonce, bodyField, sig))
	return nonce, nil
}

// ComputeProof returns the Velvet-Proof header value for a response.
func ComputeProof(key []byte, kind, nonce string) string {
	message := authVersion + "\n" + kind + "\n" + nonce
	return base64.RawURLEncoding.EncodeToString(computeHMAC(key, message))
}

// VerifyProof validates a Velvet-Proof response header in constant time.
func VerifyProof(header string, key []byte, kind, nonce string) bool {
	if len(key) < MinKeyLength || nonce == "" {
		return false
	}
	header = strings.TrimSpace(header)
	if header == "" {
		return false
	}
	got, err := base64.RawURLEncoding.DecodeString(header)
	if err != nil || len(got) != sha256.Size {
		return false
	}
	expected := computeHMAC(key, authVersion+"\n"+kind+"\n"+nonce)
	return hmac.Equal(got, expected)
}

type replayCache struct {
	mu       sync.Mutex
	capacity int
	ttl      time.Duration
	entries  map[string]struct{}
	expiry   list.List
}

type replayNonce struct {
	nonce   string
	expires time.Time
}

func newReplayCache(capacity int, ttl time.Duration) *replayCache {
	if capacity <= 0 {
		capacity = defaultReplayCapacity
	}
	if ttl <= 0 {
		ttl = replayTTL
	}
	return &replayCache{
		capacity: capacity,
		ttl:      ttl,
		entries:  make(map[string]struct{}),
	}
}

func (cache *replayCache) add(nonce string, clock func() time.Time) bool {
	cache.mu.Lock()
	defer cache.mu.Unlock()
	now := clock()
	for oldest := cache.expiry.Front(); oldest != nil; oldest = cache.expiry.Front() {
		entry := oldest.Value.(replayNonce)
		if now.Before(entry.expires) {
			break
		}
		delete(cache.entries, entry.nonce)
		cache.expiry.Remove(oldest)
	}
	if _, seen := cache.entries[nonce]; seen || len(cache.entries) >= cache.capacity {
		return false
	}
	cache.entries[nonce] = struct{}{}
	cache.expiry.PushBack(replayNonce{nonce: nonce, expires: now.Add(cache.ttl)})
	return true
}

// Authenticator verifies signed requests and prevents replay within replayTTL.
type Authenticator struct {
	keys   map[string][]byte
	now    func() time.Time
	replay map[string]*replayCache
}

// NewAuthenticator builds an Authenticator for the provided worker-to-key map.
func NewAuthenticator(keys map[string][]byte) *Authenticator {
	copied := make(map[string][]byte, len(keys))
	replay := make(map[string]*replayCache, len(keys))
	for name, key := range keys {
		copied[name] = append([]byte(nil), key...)
		replay[name] = newReplayCache(defaultReplayCapacity, replayTTL)
	}
	return &Authenticator{
		keys:   copied,
		now:    time.Now,
		replay: replay,
	}
}

// Key returns a copy of the worker's key if present.
func (auth *Authenticator) Key(worker string) ([]byte, bool) {
	key, ok := auth.keys[worker]
	if !ok {
		return nil, false
	}
	return append([]byte(nil), key...), true
}

func (auth *Authenticator) clock() time.Time {
	if auth.now != nil {
		return auth.now()
	}
	return time.Now()
}

type requestAuthorization struct {
	worker, nonce string
	timestamp     time.Time
	digest        [sha256.Size]byte
}

func validAuthTimestamp(timestamp, now time.Time) bool {
	return !timestamp.Before(now.Add(-maxClockSkew)) && !timestamp.After(now.Add(maxClockSkew))
}

// authenticateHeader verifies the signed digest and claims the nonce before
// a body read. Even an interrupted submission needs a fresh nonce on retry.
func (auth *Authenticator) authenticateHeader(request *http.Request, direction string) (requestAuthorization, bool) {
	headers := request.Header.Values("Authorization")
	if len(headers) != 1 || len(headers[0]) > maxAuthorizationBytes {
		return requestAuthorization{}, false
	}
	header := strings.TrimSpace(headers[0])
	params, found := strings.CutPrefix(header, authScheme+" ")
	if !found {
		return requestAuthorization{}, false
	}
	fields := map[string]string{}
	for _, part := range strings.Split(params, ",") {
		name, value, hasEq := strings.Cut(strings.TrimSpace(part), "=")
		if !hasEq || name == "" || value == "" {
			return requestAuthorization{}, false
		}
		if _, dup := fields[name]; dup {
			return requestAuthorization{}, false
		}
		fields[name] = value
	}
	var digest [sha256.Size]byte
	if request.Method == http.MethodPost {
		encoded := fields["sha256"]
		if len(fields) != 5 || len(encoded) != hex.EncodedLen(sha256.Size) {
			return requestAuthorization{}, false
		}
		if _, err := hex.Decode(digest[:], []byte(encoded)); err != nil || hex.EncodeToString(digest[:]) != encoded {
			return requestAuthorization{}, false
		}
	} else {
		if len(fields) != 4 {
			return requestAuthorization{}, false
		}
		digest = sha256.Sum256(nil)
	}
	worker := fields["key"]
	tsText := fields["ts"]
	nonce := fields["nonce"]
	sigText := fields["sig"]
	if !remotedevice.ValidWorkerName(worker) || tsText == "" || nonce == "" || sigText == "" {
		return requestAuthorization{}, false
	}
	ts, err := strconv.ParseInt(tsText, 10, 64)
	if err != nil {
		return requestAuthorization{}, false
	}
	timestamp := time.Unix(ts, 0)
	if !validAuthTimestamp(timestamp, auth.clock()) {
		return requestAuthorization{}, false
	}
	decodedNonce, err := base64.RawURLEncoding.DecodeString(nonce)
	if err != nil || len(decodedNonce) != nonceBytes || base64.RawURLEncoding.EncodeToString(decodedNonce) != nonce {
		return requestAuthorization{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(sigText)
	if err != nil || len(sig) != sha256.Size {
		return requestAuthorization{}, false
	}
	key, exists := auth.keys[worker]
	if !exists || len(key) < MinKeyLength {
		return requestAuthorization{}, false
	}
	text := canonicalRequestText(worker, direction, request.Method, request.URL.RequestURI(), tsText, nonce, digest)
	if !hmac.Equal(sig, computeHMAC(key, text)) || !auth.replay[worker].add(nonce, auth.clock) {
		return requestAuthorization{}, false
	}
	return requestAuthorization{worker: worker, nonce: nonce, timestamp: timestamp, digest: digest}, true
}

// verifyBody also rechecks the time window after a potentially slow upload.
func (auth *Authenticator) verifyBody(signed requestAuthorization, body []byte) bool {
	return validAuthTimestamp(signed.timestamp, auth.clock()) && sha256.Sum256(body) == signed.digest
}

// VerifyRequest checks the Authorization header, timestamp window, HMAC and replay cache.
func (auth *Authenticator) VerifyRequest(request *http.Request, direction string, body []byte) (worker, nonce string, ok bool) {
	signed, ok := auth.authenticateHeader(request, direction)
	if !ok || !auth.verifyBody(signed, body) {
		return "", "", false
	}
	return signed.worker, signed.nonce, true
}
