package extensionbroker

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

const (
	maximumAllowedHosts = 16
	// maximumProviderHosts covers every host an administrator can approve
	// for one provider (its endpoint and up to 50 image hosts) so an
	// approval never fails a fetch at run time.
	maximumProviderHosts = 64
	maximumRequestBytes  = 1 << 20
	// maximumResponseBytes matches the manifest's result limit; the body is
	// buffered and handed to a module capped at 256 MiB of memory.
	maximumResponseBytes = 16 << 20
	maximumRequestBudget = 16
	maximumTimeout       = 30 * time.Second
	maximumRedirects     = 3
	maximumHeaderBytes   = 16 << 10
	// maximumRequestInterval bounds one host's pacing interval.
	maximumRequestInterval = time.Minute
)

// MaximumRetryAfter bounds a provider's Retry-After, as Core's built-in
// provider requests did; a longer delay is clamped to it.
const MaximumRetryAfter = 365 * 24 * time.Hour

var hostLabelPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?$`)

type Config struct {
	Credentials           CredentialStore
	Audit                 AuditRecorder
	RoundTripper          http.RoundTripper
	Resolver              AddressResolver
	DialContext           DialContextFunc
	MaxConcurrentRequests int
	// SelfPorts lists required Core ports, blocked locally or globally if interfaces are unknown.
	SelfPorts []int
	// LocalAddresses lists this host's interface addresses; nil uses
	// net.InterfaceAddrs.
	LocalAddresses func() ([]net.Addr, error)
}

type Service struct {
	credentials CredentialStore
	audit       AuditRecorder
	transport   http.RoundTripper
	// localTransport serves local-network base URLs only.
	localTransport http.RoundTripper
	admission      chan struct{}
	// pacers holds one *hostPacer per extension and host.
	pacers sync.Map
}

type Invocation struct {
	service   *Service
	policy    compiledPolicy
	remaining atomic.Int64
}

type compiledPolicy struct {
	extensionID string
	// hosts maps each allowed host to whether a credential may reach it.
	hosts            map[string]bool
	methods          map[string]struct{}
	maxRequestBytes  int64
	maxResponseBytes int64
	timeout          time.Duration
	maxRedirects     int
	credentials      CredentialStore
	// baseURL confines requests to the provider base URL's host.
	baseURL   providerBaseURL
	intervals map[string]time.Duration
}

func New(config Config) (*Service, error) {
	if config.Credentials == nil || config.Audit == nil || config.MaxConcurrentRequests < 1 || config.MaxConcurrentRequests > 32 {
		return nil, fmt.Errorf("%w: invalid broker configuration", ErrDenied)
	}
	if len(config.SelfPorts) == 0 {
		return nil, fmt.Errorf("%w: invalid broker configuration", ErrDenied)
	}
	for _, port := range config.SelfPorts {
		if port < 1 || port > 65535 {
			return nil, fmt.Errorf("%w: invalid broker configuration", ErrDenied)
		}
	}
	transport, localTransport := config.RoundTripper, config.RoundTripper
	if transport == nil {
		transport = newSafeTransport(config.Resolver, config.DialContext)
		localTransport = newLocalTransport(config.Resolver, config.DialContext,
			localDialRules{selfPorts: append([]int(nil), config.SelfPorts...), interfaces: config.LocalAddresses})
	}
	return &Service{credentials: config.Credentials, audit: config.Audit, transport: transport, localTransport: localTransport,
		admission: make(chan struct{}, config.MaxConcurrentRequests)}, nil
}

func (service *Service) Begin(policy Policy) (*Invocation, error) {
	compiled, err := compilePolicy(policy)
	if err != nil {
		return nil, err
	}
	invocation := &Invocation{service: service, policy: compiled}
	invocation.remaining.Store(int64(policy.MaxRequests))
	return invocation, nil
}

func (service *Service) CloseIdleConnections() {
	for _, transport := range []http.RoundTripper{service.transport, service.localTransport} {
		if closer, ok := transport.(interface{ CloseIdleConnections() }); ok {
			closer.CloseIdleConnections()
		}
	}
}

func (invocation *Invocation) Do(ctx context.Context, request Request) (Response, error) {
	if invocation.remaining.Add(-1) < 0 {
		return Response{}, ErrBudgetExhausted
	}
	method, target, err := invocation.policy.validateRequest(request)
	if err == nil && strings.TrimSpace(request.CredentialHandle) != "" && !invocation.policy.hosts[strings.ToLower(target.Hostname())] {
		err = fmt.Errorf("%w: credentials are not sent to this host", ErrDenied)
	}
	if err != nil {
		if auditErr := invocation.auditDeniedRequest(ctx, request); auditErr != nil {
			return Response{}, auditErr
		}
		return Response{}, err
	}
	audit := AuditEvent{ContractVersion: ContractVersion, ExtensionID: invocation.policy.extensionID,
		RequestID: request.RequestID, Method: method, Host: target.Hostname(), Outcome: "attempted", OccurredAt: time.Now().UTC()}
	if err := invocation.service.audit.RecordExtensionBrokerAudit(ctx, audit); err != nil {
		return Response{}, fmt.Errorf("%w: record attempted request", ErrAuditUnavailable)
	}
	credential, err := invocation.resolveCredential(ctx, request.CredentialHandle)
	if err != nil {
		outcome := "denied"
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			outcome = "cancelled"
		}
		_ = invocation.recordOutcome(ctx, audit, outcome, 0)
		return Response{}, err
	}
	// A query credential never joins a parameter the extension wrote: that
	// would send two values, or let the extension choose which one counts.
	if credential.QueryName != "" && !queryCredentialFits(target, credential.QueryName) {
		_ = invocation.recordOutcome(ctx, audit, "denied", 0)
		return Response{}, fmt.Errorf("%w: the URL already carries the credential parameter", ErrDenied)
	}
	if interval := invocation.policy.intervals[strings.ToLower(target.Hostname())]; interval > 0 {
		if err := invocation.service.pace(ctx, invocation.policy.extensionID, strings.ToLower(target.Hostname()), interval); err != nil {
			_ = invocation.recordOutcome(ctx, audit, "cancelled", 0)
			return Response{}, err
		}
	}
	select {
	case invocation.service.admission <- struct{}{}:
		defer func() { <-invocation.service.admission }()
	case <-ctx.Done():
		_ = invocation.recordOutcome(ctx, audit, "cancelled", 0)
		return Response{}, ctx.Err()
	}
	requestContext, cancel := context.WithTimeout(ctx, invocation.policy.timeout)
	defer cancel()
	httpRequest, err := http.NewRequestWithContext(requestContext, method, target.String(), bytes.NewReader(request.Body))
	if err != nil {
		_ = invocation.recordOutcome(context.WithoutCancel(ctx), audit, "failed", 0)
		return Response{}, fmt.Errorf("build broker request: %w", err)
	}
	for name, value := range request.Headers {
		httpRequest.Header.Set(name, value)
	}
	if credential.HeaderName != "" {
		httpRequest.Header.Set(credential.HeaderName, credential.HeaderValue)
	}
	// The request was built from the extension's URL, so no error above can
	// quote the value; it joins the URL only now, and every client error
	// below, which would quote the URL, is replaced by a classified one.
	if credential.QueryName != "" {
		httpRequest.URL.RawQuery = appendQueryCredential(httpRequest.URL.RawQuery, credential)
	}
	hasCredential := credential.HeaderName != "" || credential.QueryName != ""
	transport := invocation.service.transport
	if invocation.policy.baseURL.local && invocation.policy.baseURL.hostMatches(target) {
		transport = invocation.service.localTransport
	}
	client := &http.Client{Transport: transport, CheckRedirect: invocation.redirectPolicy(target.Hostname(), hasCredential)}
	httpResponse, err := client.Do(httpRequest)
	if err != nil {
		outcome := "failed"
		classified := ErrRequestFailed
		if requestContext.Err() != nil {
			outcome = "cancelled"
			classified = requestContext.Err()
		} else if errors.Is(err, ErrDenied) {
			outcome = "denied"
			classified = ErrDenied
		}
		_ = invocation.recordOutcome(ctx, audit, outcome, 0)
		return Response{}, classified
	}
	defer httpResponse.Body.Close()
	body, err := io.ReadAll(io.LimitReader(httpResponse.Body, invocation.policy.maxResponseBytes+1))
	if err != nil {
		_ = invocation.recordOutcome(ctx, audit, "failed", httpResponse.StatusCode)
		return Response{}, ErrRequestFailed
	}
	if int64(len(body)) > invocation.policy.maxResponseBytes {
		_ = invocation.recordOutcome(ctx, audit, "rejected", httpResponse.StatusCode)
		return Response{}, ErrResponseTooLarge
	}
	if err := invocation.recordOutcome(ctx, audit, "completed", httpResponse.StatusCode); err != nil {
		return Response{}, err
	}
	retryAfter, hasRetryAfter := responseRetryAfter(httpResponse.StatusCode, httpResponse.Header, time.Now())
	headers := filteredResponseHeaders(httpResponse.Header)
	if hasRetryAfter {
		headers.Set("Retry-After", strconv.FormatInt(int64(retryAfter/time.Second), 10))
	}
	if credential.QueryValue != "" {
		// A provider may echo its request URL (an error page, a next-page
		// link); the extension, and anything it stores, never sees the key.
		body = redactSecret(body, credential.QueryValue)
		for _, values := range headers {
			for index, value := range values {
				values[index] = string(redactSecret([]byte(value), credential.QueryValue))
			}
		}
	}
	return Response{StatusCode: httpResponse.StatusCode, Headers: headers, Body: body, RetryAfter: retryAfter}, nil
}

func (invocation *Invocation) auditDeniedRequest(ctx context.Context, request Request) error {
	target, err := url.Parse(request.URL)
	host := ""
	if target != nil {
		host = strings.ToLower(target.Hostname())
	}
	method := strings.ToUpper(strings.TrimSpace(request.Method))
	if err != nil || !validDomainName(host) || len(request.RequestID) < 1 || len(request.RequestID) > 64 ||
		strings.ContainsAny(request.RequestID, "\x00\r\n") || (method != http.MethodGet && method != http.MethodPost) {
		return nil
	}
	event := AuditEvent{ContractVersion: ContractVersion, ExtensionID: invocation.policy.extensionID,
		RequestID: request.RequestID, Method: method, Host: host, Outcome: "denied", OccurredAt: time.Now().UTC()}
	if err := invocation.service.audit.RecordExtensionBrokerAudit(ctx, event); err != nil {
		return fmt.Errorf("%w: record denied request", ErrAuditUnavailable)
	}
	return nil
}

func (invocation *Invocation) resolveCredential(ctx context.Context, handle string) (Credential, error) {
	handle = strings.TrimSpace(handle)
	if handle == "" {
		return Credential{}, nil
	}
	if !credentialHandlePattern.MatchString(handle) {
		return Credential{}, ErrCredentialUnavailable
	}
	store := invocation.service.credentials
	if invocation.policy.credentials != nil {
		store = invocation.policy.credentials
	}
	credential, err := store.ResolveExtensionCredential(ctx, invocation.policy.extensionID, handle)
	if err != nil {
		if ctx.Err() != nil {
			return Credential{}, ctx.Err()
		}
		return Credential{}, ErrCredentialUnavailable
	}
	if credential.QueryName != "" || credential.QueryValue != "" {
		if credential.HeaderName != "" || credential.HeaderValue != "" || !queryCredentialPattern.MatchString(credential.QueryName) ||
			!validCredentialValue(credential.QueryValue) {
			return Credential{}, ErrCredentialUnavailable
		}
		return credential, nil
	}
	credential.HeaderName = http.CanonicalHeaderKey(strings.TrimSpace(credential.HeaderName))
	if !validCredentialHeader(credential.HeaderName) || !validCredentialValue(credential.HeaderValue) {
		return Credential{}, ErrCredentialUnavailable
	}
	return credential, nil
}

func validCredentialValue(value string) bool {
	return value != "" && len(value) <= 8192 && !strings.ContainsAny(value, "\x00\r\n")
}

// queryCredentialPattern bounds the parameter name a credential store may
// choose for a query credential.
var queryCredentialPattern = regexp.MustCompile(`^[a-z][a-z0-9_]{0,31}$`)

// queryCredentialFits reports whether name can be appended to target's
// query: the query parses, and no parameter already has that name in any
// letter case.
func queryCredentialFits(target *url.URL, name string) bool {
	values, err := url.ParseQuery(target.RawQuery)
	if err != nil {
		return false
	}
	for key := range values {
		if strings.EqualFold(key, name) {
			return false
		}
	}
	return true
}

func appendQueryCredential(rawQuery string, credential Credential) string {
	parameter := url.QueryEscape(credential.QueryName) + "=" + url.QueryEscape(credential.QueryValue)
	if rawQuery == "" {
		return parameter
	}
	return rawQuery + "&" + parameter
}

// redactedSecret replaces a query credential wherever a response repeats it.
const redactedSecret = "[redacted]"

// redactSecret removes secret from value, as written and URL-encoded.
func redactSecret(value []byte, secret string) []byte {
	for _, spelling := range []string{secret, url.QueryEscape(secret), url.PathEscape(secret)} {
		value = bytes.ReplaceAll(value, []byte(spelling), []byte(redactedSecret))
	}
	return value
}

func (invocation *Invocation) recordOutcome(ctx context.Context, base AuditEvent, outcome string, status int) error {
	auditContext, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	base.Outcome = outcome
	base.StatusCode = status
	base.OccurredAt = time.Now().UTC()
	if err := invocation.service.audit.RecordExtensionBrokerAudit(auditContext, base); err != nil {
		return fmt.Errorf("%w: record request outcome", ErrAuditUnavailable)
	}
	return nil
}

func (invocation *Invocation) redirectPolicy(sourceHost string, hasCredential bool) func(*http.Request, []*http.Request) error {
	return func(request *http.Request, previous []*http.Request) error {
		if len(previous) > invocation.policy.maxRedirects {
			return fmt.Errorf("%w: redirect limit exceeded", ErrDenied)
		}
		if err := invocation.policy.validateURL(request.URL); err != nil {
			return err
		}
		if hasCredential && !strings.EqualFold(sourceHost, request.URL.Hostname()) {
			return fmt.Errorf("%w: credentialed cross-host redirect", ErrDenied)
		}
		return nil
	}
}

var privateBrokerID = regexp.MustCompile(`^private\.velvetproject\.[a-z0-9.-]{1,108}$`)

// ValidBrokerID keeps broker policy and audit validation aligned. Private
// releases do not gain access to official environment credential bindings.
func ValidBrokerID(id string) bool {
	return extensionIDPattern.MatchString(id) || privateBrokerID.MatchString(id)
}

func compilePolicy(policy Policy) (compiledPolicy, error) {
	policy.ExtensionID = strings.TrimSpace(policy.ExtensionID)
	if !ValidBrokerID(policy.ExtensionID) || (len(policy.AllowedHosts) < 1 && !policy.ProviderEndpointHosts) ||
		len(policy.AllowedHosts) > maximumAllowedHosts || len(policy.ProviderHosts) > maximumProviderHosts ||
		(len(policy.ProviderHosts) > 0 && !policy.ProviderEndpointHosts) ||
		len(policy.AllowedMethods) < 1 || len(policy.AllowedMethods) > 4 || policy.MaxRequests < 1 || policy.MaxRequests > maximumRequestBudget ||
		policy.MaxRequestBytes < 0 || policy.MaxRequestBytes > maximumRequestBytes || policy.MaxResponseBytes < 1 ||
		policy.MaxResponseBytes > maximumResponseBytes || policy.Timeout <= 0 || policy.Timeout > maximumTimeout ||
		policy.MaxRedirects < 0 || policy.MaxRedirects > maximumRedirects {
		return compiledPolicy{}, fmt.Errorf("%w: invalid extension policy", ErrDenied)
	}
	compiled := compiledPolicy{extensionID: policy.ExtensionID, hosts: make(map[string]bool, len(policy.AllowedHosts)+len(policy.ProviderHosts)),
		methods: make(map[string]struct{}, len(policy.AllowedMethods)), maxRequestBytes: policy.MaxRequestBytes,
		maxResponseBytes: policy.MaxResponseBytes, timeout: policy.Timeout, maxRedirects: policy.MaxRedirects,
		credentials: policy.Credentials}
	for _, host := range policy.AllowedHosts {
		host = strings.ToLower(strings.TrimSpace(host))
		if !validDomainName(host) {
			return compiledPolicy{}, fmt.Errorf("%w: invalid allowed host", ErrDenied)
		}
		if _, duplicate := compiled.hosts[host]; duplicate {
			return compiledPolicy{}, fmt.Errorf("%w: duplicate allowed host", ErrDenied)
		}
		compiled.hosts[host] = true
	}
	// A provider host may repeat a manifest host or another provider host;
	// it then keeps credentials if any declaration grants them.
	if policy.ProviderBaseURL != "" {
		base, ok := parseProviderBaseURL(policy.ProviderBaseURL, policy.ProviderBaseURLLocalNetwork)
		if !ok || !policy.ProviderEndpointHosts || policy.MaxRedirects != 0 {
			return compiledPolicy{}, fmt.Errorf("%w: invalid provider base URL", ErrDenied)
		}
		compiled.baseURL = base
	} else if policy.ProviderBaseURLLocalNetwork {
		return compiledPolicy{}, fmt.Errorf("%w: invalid provider base URL", ErrDenied)
	}
	for _, provider := range policy.ProviderHosts {
		host := normalizeHost(provider.Host)
		if !validDomainName(host) && !(compiled.baseURL.local && host == compiled.baseURL.host) {
			return compiledPolicy{}, fmt.Errorf("%w: invalid provider host", ErrDenied)
		}
		compiled.hosts[host] = compiled.hosts[host] || provider.Credentials
	}
	for _, method := range policy.AllowedMethods {
		method = strings.ToUpper(strings.TrimSpace(method))
		if method != http.MethodGet && method != http.MethodPost {
			return compiledPolicy{}, fmt.Errorf("%w: invalid allowed method", ErrDenied)
		}
		if _, duplicate := compiled.methods[method]; duplicate {
			return compiledPolicy{}, fmt.Errorf("%w: duplicate allowed method", ErrDenied)
		}
		compiled.methods[method] = struct{}{}
	}
	if len(policy.MinRequestIntervals) > maximumAllowedHosts {
		return compiledPolicy{}, fmt.Errorf("%w: too many paced hosts", ErrDenied)
	}
	compiled.intervals = make(map[string]time.Duration, len(policy.MinRequestIntervals))
	for host, interval := range policy.MinRequestIntervals {
		host = strings.ToLower(strings.TrimSpace(host))
		if !validDomainName(host) || interval <= 0 || interval > maximumRequestInterval {
			return compiledPolicy{}, fmt.Errorf("%w: invalid request pacing", ErrDenied)
		}
		compiled.intervals[host] = interval
	}
	return compiled, nil
}

// ParseProviderBaseURL normalizes an administrator-entered provider base
// URL: https on the default port, a domain name, and a plain path with no
// query, fragment, user information, or dot segments. It returns the URL
// without a trailing slash.
func ParseProviderBaseURL(raw string) (string, bool) {
	base, ok := parseProviderBaseURL(raw, false)
	return base.String(), ok
}

// ParseLocalProviderBaseURL is ParseProviderBaseURL for a local-network base
// URL: http or https, any port, and a domain, single-label or IP host.
func ParseLocalProviderBaseURL(raw string) (string, bool) {
	base, ok := parseProviderBaseURL(raw, true)
	return base.String(), ok
}

// providerBaseURL is a parsed base URL; port is always explicit.
type providerBaseURL struct {
	scheme, host, port, path string
	local                    bool
}

func (base providerBaseURL) String() string {
	if base.host == "" {
		return ""
	}
	host := base.host
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	if base.local && base.port != defaultPort(base.scheme) {
		host += ":" + base.port
	}
	return base.scheme + "://" + host + base.path
}

func (base providerBaseURL) hostMatches(target *url.URL) bool {
	return base.host != "" && normalizeHost(target.Hostname()) == base.host
}

func defaultPort(scheme string) string {
	if scheme == "http" {
		return "80"
	}
	return "443"
}

func parseProviderBaseURL(raw string, local bool) (providerBaseURL, bool) {
	raw = strings.TrimSpace(raw)
	target, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || target.User != nil || target.Opaque != "" || target.RawQuery != "" ||
		target.ForceQuery || target.Fragment != "" || strings.ContainsAny(raw, "?#") ||
		(target.Scheme != "https" && !(local && target.Scheme == "http")) {
		return providerBaseURL{}, false
	}
	base := providerBaseURL{scheme: target.Scheme, host: normalizeHost(target.Hostname()), port: target.Port(),
		path: strings.TrimSuffix(target.Path, "/"), local: local}
	if base.port == "" {
		base.port = defaultPort(base.scheme)
	}
	if number, err := strconv.Atoi(base.port); err != nil || number < 1 || number > 65535 || strconv.Itoa(number) != base.port ||
		(!local && base.port != "443") || !plainURLPath(target, base.path) {
		return providerBaseURL{}, false
	}
	if !validDomainName(base.host) && !(local && validLocalHost(base.host)) {
		return providerBaseURL{}, false
	}
	return base, true
}

// validLocalHost accepts a single-label name or an IP address without a zone.
func validLocalHost(host string) bool {
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Zone() == ""
	}
	return hostLabelPattern.MatchString(host)
}

// normalizeHost lowercases a host and writes an IP address canonically.
func normalizeHost(host string) string {
	host = strings.ToLower(strings.TrimSpace(host))
	if address, err := netip.ParseAddr(host); err == nil {
		return address.Unmap().String()
	}
	return host
}

// plainURLPath accepts an unescaped path with no dot segments.
func plainURLPath(target *url.URL, value string) bool {
	if target.RawPath != "" || !plainPathPattern.MatchString(value) {
		return false
	}
	for _, segment := range strings.Split(value, "/") {
		if segment == "." || segment == ".." {
			return false
		}
	}
	return true
}

var plainPathPattern = regexp.MustCompile(`^(?:/[A-Za-z0-9._~!$&'()*+,;=:@-]*)*$`)

// hostPacer serializes one extension's requests to one host.
type hostPacer struct {
	turn chan struct{}
	next time.Time // read and written only while holding turn
}

// pace waits until interval has passed since the previous request this
// extension sent to host, in any invocation.
func (service *Service) pace(ctx context.Context, extensionID, host string, interval time.Duration) error {
	value, _ := service.pacers.LoadOrStore(extensionID+"\x00"+host, &hostPacer{turn: make(chan struct{}, 1)})
	pacer := value.(*hostPacer)
	select {
	case pacer.turn <- struct{}{}:
		defer func() { <-pacer.turn }()
	case <-ctx.Done():
		return ctx.Err()
	}
	if delay := time.Until(pacer.next); delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	pacer.next = time.Now().Add(interval)
	return nil
}

func ValidatePolicy(policy Policy) error {
	_, err := compilePolicy(policy)
	return err
}

func (policy compiledPolicy) validateRequest(request Request) (string, *url.URL, error) {
	method := strings.ToUpper(strings.TrimSpace(request.Method))
	if _, allowed := policy.methods[method]; !allowed || len(request.URL) == 0 || len(request.URL) > 2048 ||
		len(request.RequestID) < 1 || len(request.RequestID) > 64 || strings.ContainsAny(request.RequestID, "\x00\r\n") ||
		int64(len(request.Body)) > policy.maxRequestBytes {
		return "", nil, fmt.Errorf("%w: request violates policy", ErrDenied)
	}
	if (method == http.MethodGet && len(request.Body) != 0) || !validRequestHeaders(request.Headers) {
		return "", nil, fmt.Errorf("%w: request headers or body are invalid", ErrDenied)
	}
	target, err := url.Parse(request.URL)
	if err != nil || policy.validateURL(target) != nil {
		return "", nil, fmt.Errorf("%w: target URL is not allowed", ErrDenied)
	}
	return method, target, nil
}

func (policy compiledPolicy) validateURL(target *url.URL) error {
	if target == nil || target.User != nil || target.Fragment != "" {
		return ErrDenied
	}
	base := policy.baseURL
	if !base.hostMatches(target) {
		if target.Scheme != "https" || (target.Port() != "" && target.Port() != "443") || net.ParseIP(target.Hostname()) != nil {
			return ErrDenied
		}
		if _, allowed := policy.hosts[strings.ToLower(target.Hostname())]; !allowed {
			return ErrDenied
		}
		return nil
	}
	port := target.Port()
	if port == "" {
		port = defaultPort(target.Scheme)
	}
	if _, allowed := policy.hosts[base.host]; !allowed || target.Scheme != base.scheme || port != base.port ||
		!plainURLPath(target, target.Path) || (target.Path != base.path && !strings.HasPrefix(target.Path, base.path+"/")) {
		return ErrDenied
	}
	return nil
}

func validDomainName(host string) bool {
	if host == "" || len(host) > 120 || strings.HasSuffix(host, ".") || strings.ContainsAny(host, "*:/") || net.ParseIP(host) != nil {
		return false
	}
	for _, label := range strings.Split(host, ".") {
		if !hostLabelPattern.MatchString(label) {
			return false
		}
	}
	return strings.Contains(host, ".")
}

func validRequestHeaders(headers map[string]string) bool {
	if len(headers) > 32 {
		return false
	}
	total := 0
	for name, value := range headers {
		canonical := http.CanonicalHeaderKey(strings.TrimSpace(name))
		if !validHeaderToken(canonical) || len(value) > 4096 || strings.ContainsAny(value, "\x00\r\n") {
			return false
		}
		switch strings.ToLower(canonical) {
		case "accept", "accept-language", "content-type", "if-none-match", "if-modified-since", "user-agent":
		default:
			return false
		}
		total += len(canonical) + len(value)
	}
	return total <= maximumHeaderBytes
}

func filteredResponseHeaders(headers http.Header) http.Header {
	filtered := make(http.Header)
	for _, name := range []string{"Content-Type", "ETag", "Last-Modified", "Cache-Control"} {
		if value := headers.Values(name); len(value) != 0 {
			filtered[name] = append([]string(nil), value...)
		}
	}
	return filtered
}

// responseRetryAfter reads a 429 or 503 response's Retry-After, either
// integer seconds or an HTTP-date, as a whole-second delay from now. Core
// parses it so an extension, which has no trusted clock, never compares
// dates; a past date is no delay, and a delay beyond MaximumRetryAfter is
// clamped. Any other status, or a value that is neither form, has none.
func responseRetryAfter(status int, headers http.Header, now time.Time) (time.Duration, bool) {
	if status != http.StatusTooManyRequests && status != http.StatusServiceUnavailable {
		return 0, false
	}
	value := strings.TrimSpace(headers.Get("Retry-After"))
	if value == "" {
		return 0, false
	}
	maximumSeconds := int64(MaximumRetryAfter / time.Second)
	if seconds, err := strconv.ParseInt(value, 10, 64); err == nil || errors.Is(err, strconv.ErrRange) {
		if seconds < 0 {
			return 0, false
		}
		return time.Duration(min(seconds, maximumSeconds)) * time.Second, true
	}
	date, err := http.ParseTime(value)
	if err != nil {
		return 0, false
	}
	delay := date.Sub(now)
	if delay <= 0 {
		return 0, true
	}
	seconds := int64((delay + time.Second - 1) / time.Second)
	return time.Duration(min(seconds, maximumSeconds)) * time.Second, true
}
