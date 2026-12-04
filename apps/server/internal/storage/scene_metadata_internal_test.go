package storage

import "testing"

func TestSceneURLKey(t *testing.T) {
	t.Parallel()
	for _, test := range []struct{ url, key string }{
		{"https://www.EXAMPLE.test/Films/x/", "http://example.test/Films/x"},
		{"http://example.test/Films/x", "http://example.test/Films/x"},
		{"https://www.www.example.test:8080/", "http://www.example.test:8080"},
		{"https://EXAMPLE.test/x/?z=2&a=%2f#Clip%2F", "http://example.test/x?z=2&a=%2f#Clip%2F"},
		{"https://example.test/x%2F/?#", "http://example.test/x%2F?#"},
		{"https://example.test/x//", "http://example.test/x/"},
		{"ftp://www.EXAMPLE.test/x/", "ftp://www.EXAMPLE.test/x/"},
	} {
		if got := sceneURLKey(test.url); got != test.key {
			t.Errorf("key for %q = %q, want %q", test.url, got, test.key)
		}
	}
}
