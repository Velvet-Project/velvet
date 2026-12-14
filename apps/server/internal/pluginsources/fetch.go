package pluginsources

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/netguard"
)

const MaxIndexBytes int64 = 4 << 20
const MaxPackageBytes int64 = 90 << 20
const DownloadTimeout = 60 * time.Second
const MaxRedirects = 5

var ErrInvalidSource = errors.New("invalid plugin source URL")

// ErrDocumentNotFound reports an HTTP 404 from a source.
var ErrDocumentNotFound = fmt.Errorf("plugin source returned HTTP %d", http.StatusNotFound)

// Fetcher is the catalog's port to plugin sources: it returns the document at
// a URL the catalog has already validated, bounded by limit bytes.
type Fetcher interface {
	Fetch(ctx context.Context, url string, limit int64) ([]byte, error)
}

// HTTPSFetcher fetches over HTTPS through the netguard transport, which checks
// DNS at every connection and dials the checked address. Loopback HTTP is
// allowed only when the configuration explicitly permits it.
type HTTPSFetcher struct {
	config Config
	http   *http.Client
}

func NewHTTPSFetcher(config Config) *HTTPSFetcher {
	transport := netguard.NewTransport()
	transport.MaxResponseHeaderBytes = 64 << 10
	transport.MaxConnsPerHost = 4
	transport.DisableCompression = true
	if config.AllowLoopbackHTTP {
		guarded := transport.DialContext
		transport.DialContext = func(ctx context.Context, network, address string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(address)
			if err != nil {
				return nil, err
			}
			// Only literal loopback addresses and localhost gain the development exception.
			if loopbackHost(host) {
				ips, err := net.DefaultResolver.LookupIPAddr(ctx, host)
				if err != nil {
					return nil, err
				}
				if len(ips) == 0 {
					return nil, ErrInvalidSource
				}
				for _, ip := range ips {
					if !ip.IP.IsLoopback() {
						return nil, ErrInvalidSource
					}
				}
				dialer := net.Dialer{Timeout: 10 * time.Second}
				return dialer.DialContext(ctx, network, net.JoinHostPort(ips[0].IP.String(), port))
			}
			return guarded(ctx, network, address)
		}
	}
	transport.IdleConnTimeout = 30 * time.Second
	client := &HTTPSFetcher{config: config}
	client.http = &http.Client{Transport: transport, Timeout: DownloadTimeout, CheckRedirect: func(request *http.Request, via []*http.Request) error {
		if len(via) > MaxRedirects {
			return errors.New("too many plugin redirects")
		}
		return config.ValidateURL(request.URL.String())
	}}
	return client
}

func loopbackHost(host string) bool {
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	return err == nil && ip.Unmap().IsLoopback()
}

// ValidateURL checks URL syntax and literal addresses without performing startup I/O.
func (config Config) ValidateURL(raw string) error {
	target, err := url.Parse(raw)
	if err != nil || len(raw) > 2048 || target.Hostname() == "" || target.User != nil || target.Fragment != "" || strings.Contains(target.Hostname(), "%") {
		return ErrInvalidSource
	}
	loopback := config.AllowLoopbackHTTP && loopbackHost(target.Hostname())
	if target.Scheme != "https" && !(target.Scheme == "http" && loopback) {
		return ErrInvalidSource
	}
	if ip, err := netip.ParseAddr(target.Hostname()); err == nil && !netguard.IsPublicAddr(ip) && !loopback {
		return ErrInvalidSource
	}
	if strings.EqualFold(target.Hostname(), "localhost") && !loopback {
		return ErrInvalidSource
	}
	return nil
}

// ValidateSource checks DNS before persisting a source; the transport repeats the
// check at every connection and dials the checked numeric address.
func (config Config) ValidateSource(ctx context.Context, raw string) error {
	if err := config.ValidateURL(raw); err != nil {
		return err
	}
	target, _ := url.Parse(raw)
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	ips, err := net.DefaultResolver.LookupIPAddr(ctx, target.Hostname())
	if err != nil || len(ips) == 0 {
		return ErrInvalidSource
	}
	for _, ip := range ips {
		addr, ok := netip.AddrFromSlice(ip.IP)
		if !ok || (!netguard.IsPublicAddr(addr) && !(config.AllowLoopbackHTTP && loopbackHost(target.Hostname()) && ip.IP.IsLoopback())) {
			return ErrInvalidSource
		}
	}
	return nil
}

func (client *HTTPSFetcher) Fetch(ctx context.Context, raw string, limit int64) ([]byte, error) {
	if err := client.config.ValidateURL(raw); err != nil {
		return nil, err
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, raw, nil)
	if err != nil {
		return nil, err
	}
	response, err := client.http.Do(request)
	if err != nil {
		return nil, err
	}
	defer response.Body.Close()
	return readDocument(response, limit)
}

func readDocument(response *http.Response, limit int64) ([]byte, error) {
	if response.StatusCode == http.StatusNotFound {
		return nil, ErrDocumentNotFound
	}
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("plugin source returned HTTP %d", response.StatusCode)
	}
	if response.ContentLength > limit {
		return nil, errors.New("plugin download exceeds size limit")
	}
	bytes, err := io.ReadAll(io.LimitReader(response.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(bytes)) > limit {
		return nil, errors.New("plugin download exceeds size limit")
	}
	return bytes, nil
}

// Close releases idle connections.
func (client *HTTPSFetcher) Close() {
	if client != nil && client.http != nil {
		client.http.CloseIdleConnections()
	}
}

// MemoryFetcher serves documents from memory. It stands in for plugin sources
// in tests without sockets.
type MemoryFetcher struct {
	mu        sync.Mutex
	documents map[string][]byte
}

func NewMemoryFetcher() *MemoryFetcher {
	return &MemoryFetcher{documents: map[string][]byte{}}
}

// Serve publishes body at url.
func (fetcher *MemoryFetcher) Serve(url string, body []byte) {
	fetcher.mu.Lock()
	defer fetcher.mu.Unlock()
	fetcher.documents[url] = append([]byte(nil), body...)
}

// Unserve removes the document at url, which then answers 404.
func (fetcher *MemoryFetcher) Unserve(url string) {
	fetcher.mu.Lock()
	defer fetcher.mu.Unlock()
	delete(fetcher.documents, url)
}

// ServeIndex publishes index as JSON at url.
func (fetcher *MemoryFetcher) ServeIndex(url string, index Index) {
	body, err := json.Marshal(index)
	if err != nil {
		panic(err)
	}
	fetcher.Serve(url, body)
}

func (fetcher *MemoryFetcher) Fetch(ctx context.Context, url string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	fetcher.mu.Lock()
	body, exists := fetcher.documents[url]
	fetcher.mu.Unlock()
	if !exists {
		return nil, ErrDocumentNotFound
	}
	if int64(len(body)) > limit {
		return nil, errors.New("plugin download exceeds size limit")
	}
	return append([]byte(nil), body...), nil
}
