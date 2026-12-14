package pluginsources

import (
	"context"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

type privateTransport func(*http.Request) (*http.Response, error)

func (f privateTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestPrivateCredentialsStayAtReleaseAPI(t *testing.T) {
	file := filepath.Join(t.TempDir(), "credential")
	if err := os.WriteFile(file, []byte("example\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client := NewHTTPSFetcher(Config{PrivateTokenFile: file})
	defer client.Close()
	redirect := "https://release-assets.githubusercontent.com/file?temporary=secret"
	client.http.Transport = privateTransport(func(r *http.Request) (*http.Response, error) {
		res := &http.Response{Request: r, Header: http.Header{}, StatusCode: 200, Body: io.NopCloser(strings.NewReader("asset"))}
		switch r.URL.String() {
		case privateAssets + "7":
			if r.Header.Get("Authorization") != "Bearer example" || r.Header.Get("Accept") != "application/octet-stream" {
				t.Fatal("missing release credentials")
			}
			res.StatusCode = 302
			res.Header.Set("Location", redirect)
		default:
			if r.Header.Get("Authorization") != "" {
				t.Fatal("token escaped API")
			}
		}
		return res, nil
	})
	ctx := context.Background()
	if b, err := client.FetchPrivate(ctx, 7, 5); err != nil || string(b) != "asset" {
		t.Fatal(err)
	}
	if _, err := client.FetchPrivate(ctx, 7, 4); err == nil || strings.Contains(err.Error(), "secret") {
		t.Fatal(err)
	}
	if _, err := client.Fetch(ctx, privateAPI+"latest", 5); err != nil {
		t.Fatal(err)
	}
	redirect = "https://unrelated.example/file"
	if _, err := client.FetchPrivate(ctx, 7, 5); err != ErrInvalidSource {
		t.Fatal(err)
	}
}
