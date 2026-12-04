package extensionbroker_test

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/extensionbroker"
)

var errDialed = errors.New("dialed")

func localPolicy(baseURL, host string) extensionbroker.Policy {
	return extensionbroker.Policy{ExtensionID: "app.velvetproject.metadata.selfhosted", ProviderEndpointHosts: true,
		ProviderHosts:   []extensionbroker.ProviderHost{{Host: host, Credentials: true}, {Host: "images.example.com"}},
		ProviderBaseURL: baseURL, ProviderBaseURLLocalNetwork: true, AllowedMethods: []string{http.MethodGet},
		MaxRequests: 16, MaxResponseBytes: 4096, Timeout: 2 * time.Second}
}

// localService answers every lookup with the next answer and records dials.
type localService struct {
	mu         sync.Mutex
	answers    [][]string
	dialed     []string
	interfaces func() ([]net.Addr, error)
	// Optional in-memory dial handler.
	serve func(net.Conn)
}

func (fake *localService) service(t *testing.T) *extensionbroker.Service {
	t.Helper()
	return fake.serviceWith(t, credentialStoreFunc(nil))
}

func (fake *localService) serviceWith(t *testing.T, credentials extensionbroker.CredentialStore) *extensionbroker.Service {
	t.Helper()
	interfaces := fake.interfaces
	if interfaces == nil {
		interfaces = func() ([]net.Addr, error) {
			return []net.Addr{&net.IPNet{IP: net.ParseIP("192.168.1.10"), Mask: net.CIDRMask(24, 32)},
				&net.IPNet{IP: net.ParseIP("127.0.0.1"), Mask: net.CIDRMask(8, 32)}}, nil
		}
	}
	service, err := extensionbroker.New(extensionbroker.Config{Credentials: credentials, Audit: &auditRecorder{},
		MaxConcurrentRequests: 2, SelfPorts: []int{8080}, LocalAddresses: interfaces,
		Resolver: resolverFunc(func(context.Context, string) ([]net.IPAddr, error) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			answer := fake.answers[0]
			if len(fake.answers) > 1 {
				fake.answers = fake.answers[1:]
			}
			addresses := []net.IPAddr{}
			for _, value := range answer {
				addresses = append(addresses, net.IPAddr{IP: net.ParseIP(value)})
			}
			return addresses, nil
		}),
		DialContext: func(_ context.Context, _, address string) (net.Conn, error) {
			fake.mu.Lock()
			defer fake.mu.Unlock()
			fake.dialed = append(fake.dialed, address)
			if fake.serve == nil {
				return nil, errDialed
			}
			client, server := net.Pipe()
			go fake.serve(server)
			return client, nil
		}})
	if err != nil {
		t.Fatal(err)
	}
	return service
}

func doLocal(t *testing.T, service *extensionbroker.Service, baseURL, host, target string) error {
	t.Helper()
	invocation, err := service.Begin(localPolicy(baseURL, host))
	if err != nil {
		t.Fatalf("begin %s: %v", baseURL, err)
	}
	_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "local", Method: http.MethodGet, URL: target})
	return err
}

func TestLocalNetworkDialRules(t *testing.T) {
	tests := []struct {
		name, baseURL string
		allowed       bool
	}{
		{"private IPv4", "http://10.0.0.5:6969", true},
		{"private on a LAN", "http://192.168.1.20:6969", true},
		{"CGNAT", "http://100.64.1.1:6969", true},
		{"IPv6 ULA", "http://[fd12::1]:6969", true},
		{"loopback, other port", "http://127.0.0.1:6969", true},
		{"own address, other port", "http://192.168.1.10:6969", true},
		{"link-local", "http://169.254.10.10:6969", true},
		{"IPv6 link-local", "http://[fe80::1]:6969", true},
		{"mapped private", "http://[::ffff:192.168.1.20]:6969", true},
		{"Core's port on another host", "http://10.0.0.5:8080", true},
		{"public IPv4", "http://8.8.8.8:6969", false},
		{"public IPv4 over HTTPS", "https://8.8.8.8", false},
		{"public IPv6", "http://[2001:4860:4860::8888]:6969", false},
		{"mapped public", "http://[::ffff:8.8.8.8]:6969", false},
		{"NAT64 public", "http://[64:ff9b::808:808]:6969", false},
		{"documentation range", "http://192.0.2.10:6969", false},
		{"benchmark range", "http://198.18.0.1:6969", false},
		{"cloud metadata", "http://169.254.169.254", false},
		{"cloud metadata IPv6", "http://[fd00:ec2::254]", false},
		{"container metadata", "http://169.254.170.2", false},
		{"unspecified IPv4", "http://0.0.0.0:6969", false},
		{"unspecified IPv6", "http://[::]:6969", false},
		{"multicast", "http://224.0.0.1:6969", false},
		{"IPv6 multicast", "http://[ff02::1]:6969", false},
		{"limited broadcast", "http://255.255.255.255:6969", false},
		{"subnet broadcast", "http://192.168.1.255:6969", false},
		{"Core's port on loopback", "http://127.0.0.1:8080", false},
		{"Core's port on IPv6 loopback", "http://[::1]:8080", false},
		{"Core's port on its own address", "http://192.168.1.10:8080", false},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			fake := &localService{answers: [][]string{{"10.0.0.9"}}}
			service := fake.service(t)
			parsed, err := url.Parse(test.baseURL)
			if err != nil {
				t.Fatal(err)
			}
			host := parsed.Hostname()
			err = doLocal(t, service, test.baseURL, host, test.baseURL+"/api/v3/system/status")
			if test.allowed != errors.Is(err, extensionbroker.ErrRequestFailed) || test.allowed == errors.Is(err, extensionbroker.ErrDenied) {
				t.Fatalf("err = %v, dialed = %v, want allowed=%v", err, fake.dialed, test.allowed)
			}
			if test.allowed != (len(fake.dialed) == 1) {
				t.Fatalf("dialed = %v", fake.dialed)
			}
		})
	}
}

func TestLocalNetworkRechecksEveryDial(t *testing.T) {
	fake := &localService{answers: [][]string{{"192.168.1.20"}, {"169.254.169.254"}, {"192.168.1.20", "127.0.0.1"}}}
	service := fake.service(t)
	base := "http://whisparr:6969"
	if err := doLocal(t, service, base, "whisparr", base+"/api"); !errors.Is(err, extensionbroker.ErrRequestFailed) {
		t.Fatalf("first dial err = %v", err)
	}
	if err := doLocal(t, service, base, "whisparr", base+"/api"); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("rebound name err = %v", err)
	}
	if err := doLocal(t, service, "http://whisparr:8080", "whisparr", "http://whisparr:8080/api"); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("an answer naming Core's port on loopback err = %v", err)
	}
	if len(fake.dialed) != 1 || fake.dialed[0] != "192.168.1.20:6969" {
		t.Fatalf("dialed = %v", fake.dialed)
	}
}

func TestLocalNetworkBaseURLConfinesSchemePortAndPath(t *testing.T) {
	fake := &localService{answers: [][]string{{"192.168.1.20"}}}
	service := fake.service(t)
	base := "http://192.168.1.20:6969/whisparr"
	for _, target := range []string{"https://192.168.1.20:6969/whisparr/api", "http://192.168.1.20:6970/whisparr/api",
		"http://192.168.1.20/whisparr/api", "http://192.168.1.20:6969/other", "http://192.168.1.20:6969/whisparr/../admin",
		"http://images.example.com/a.jpg", "http://192.168.1.21:6969/whisparr/api"} {
		if err := doLocal(t, service, base, "192.168.1.20", target); !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("%s: err = %v", target, err)
		}
	}
	if len(fake.dialed) != 0 {
		t.Fatalf("dialed = %v", fake.dialed)
	}
}

func TestLocalNetworkNeedsTheOptIn(t *testing.T) {
	for _, base := range []string{"http://10.0.0.5:6969", "https://10.0.0.5", "http://whisparr", "https://media.example.com:8443"} {
		policy := localPolicy(base, "10.0.0.5")
		policy.ProviderBaseURLLocalNetwork = false
		if err := extensionbroker.ValidatePolicy(policy); !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("%s: accepted without the local-network opt-in", base)
		}
	}
	for _, base := range []string{"ftp://10.0.0.5", "http://user@10.0.0.5", "http://[fe80::1%25eth0]", "http://10.0.0.5:0",
		"http://10.0.0.5:65536", "http://10.0.0.5/a?b", "http://under_score"} {
		if _, ok := extensionbroker.ParseLocalProviderBaseURL(base); ok {
			t.Fatalf("%s: parsed", base)
		}
	}
	policy := localPolicy("", "media.example.com")
	if err := extensionbroker.ValidatePolicy(policy); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatal("the local-network flag needs a base URL")
	}
	for raw, want := range map[string]string{"http://Whisparr:80/": "http://whisparr", "https://10.0.0.5:443/app/": "https://10.0.0.5/app",
		"http://[FD12::1]:6969": "http://[fd12::1]:6969"} {
		if got, ok := extensionbroker.ParseLocalProviderBaseURL(raw); !ok || got != want {
			t.Fatalf("%s = %q, want %q", raw, got, want)
		}
	}
}

func TestLocalNetworkRefusesPublicDNSAnswers(t *testing.T) {
	for _, answer := range [][]string{{"8.8.8.8"}, {"2001:4860:4860::8888"}, {"::ffff:8.8.8.8"},
		{"192.168.1.20", "8.8.8.8"}, {"8.8.8.8", "192.168.1.20"}, {"fd12::1", "2001:4860:4860::8888"}} {
		t.Run(strings.Join(answer, ","), func(t *testing.T) {
			fake := &localService{answers: [][]string{answer}}
			base := "http://whisparr:6969"
			if err := doLocal(t, fake.service(t), base, "whisparr", base+"/api"); !errors.Is(err, extensionbroker.ErrDenied) ||
				len(fake.dialed) != 0 {
				t.Fatalf("err = %v, dialed = %v", err, fake.dialed)
			}
		})
	}
}

func TestLocalNetworkFollowsPrivateChangesButNotPublicOnes(t *testing.T) {
	fake := &localService{answers: [][]string{{"192.168.1.20"}, {"10.0.0.7"}, {"8.8.8.8"}}}
	service := fake.service(t)
	base := "http://whisparr:6969"
	for index, want := range []error{extensionbroker.ErrRequestFailed, extensionbroker.ErrRequestFailed, extensionbroker.ErrDenied} {
		if err := doLocal(t, service, base, "whisparr", base+"/api"); !errors.Is(err, want) {
			t.Fatalf("request %d: err = %v, want %v", index, err, want)
		}
	}
	if len(fake.dialed) != 2 || fake.dialed[0] != "192.168.1.20:6969" || fake.dialed[1] != "10.0.0.7:6969" {
		t.Fatalf("dialed = %v", fake.dialed)
	}
}

func TestLocalNetworkPublicAnswerGetsNoConnectionOrKey(t *testing.T) {
	var mu sync.Mutex
	keys := []string{}
	fake := &localService{answers: [][]string{{"192.168.1.20"}, {"8.8.8.8"}}, serve: func(connection net.Conn) {
		defer connection.Close()
		request, err := http.ReadRequest(bufio.NewReader(connection))
		if err != nil {
			return
		}
		mu.Lock()
		keys = append(keys, request.Header.Get("X-Api-Key"))
		mu.Unlock()
		_, _ = io.WriteString(connection, "HTTP/1.1 200 OK\r\nContent-Length: 2\r\nConnection: close\r\n\r\n{}")
	}}
	service := fake.serviceWith(t, credentialStoreFunc(func(context.Context, string, string) (extensionbroker.Credential, error) {
		return extensionbroker.Credential{HeaderName: "X-Api-Key", HeaderValue: "synthetic-key"}, nil
	}))
	base := "http://whisparr:6969"
	do := func() error {
		invocation, err := service.Begin(localPolicy(base, "whisparr"))
		if err != nil {
			t.Fatal(err)
		}
		_, err = invocation.Do(context.Background(), extensionbroker.Request{RequestID: "key", Method: http.MethodGet,
			URL: base + "/api", CredentialHandle: "provider-api"})
		return err
	}
	if err := do(); err != nil {
		t.Fatalf("private request: %v", err)
	}
	if err := do(); !errors.Is(err, extensionbroker.ErrDenied) {
		t.Fatalf("public answer err = %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(fake.dialed) != 1 || fake.dialed[0] != "192.168.1.20:6969" || len(keys) != 1 || keys[0] != "synthetic-key" {
		t.Fatalf("dialed = %v, keys = %v", fake.dialed, keys)
	}
}

func TestLocalNetworkBlocksCoresPortsWhenInterfacesAreUnknown(t *testing.T) {
	for name, interfaces := range map[string]func() ([]net.Addr, error){
		"error": func() ([]net.Addr, error) { return nil, errors.New("no interfaces") },
		"empty": func() ([]net.Addr, error) { return nil, nil },
	} {
		t.Run(name, func(t *testing.T) {
			for _, test := range []struct {
				base, host string
				answer     []string
				allowed    bool
			}{
				{"http://10.0.0.5:8080", "10.0.0.5", nil, false},
				{"http://172.18.0.3:8080", "172.18.0.3", nil, false},
				{"http://whisparr:8080", "whisparr", []string{"10.0.0.5"}, false},
				{"http://10.0.0.5:6969", "10.0.0.5", nil, true},
				{"http://whisparr:6969", "whisparr", []string{"172.18.0.3"}, true},
				{"http://127.0.0.1:6969", "127.0.0.1", nil, true},
			} {
				answer := test.answer
				if answer == nil {
					answer = []string{"10.0.0.9"}
				}
				fake := &localService{answers: [][]string{answer}, interfaces: interfaces}
				err := doLocal(t, fake.service(t), test.base, test.host, test.base+"/api")
				if test.allowed != errors.Is(err, extensionbroker.ErrRequestFailed) || test.allowed != (len(fake.dialed) == 1) {
					t.Fatalf("%s: err = %v, dialed = %v, want allowed=%v", test.base, err, fake.dialed, test.allowed)
				}
			}
		})
	}
}

func TestNewNeedsCoresListenPorts(t *testing.T) {
	for _, ports := range [][]int{nil, {}, {0}, {65536}, {8080, -1}} {
		_, err := extensionbroker.New(extensionbroker.Config{Credentials: credentialStoreFunc(nil), Audit: &auditRecorder{},
			MaxConcurrentRequests: 1, SelfPorts: ports})
		if !errors.Is(err, extensionbroker.ErrDenied) {
			t.Fatalf("SelfPorts %v: err = %v", ports, err)
		}
	}
}
