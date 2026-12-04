package clientbundle_test

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
	"github.com/Velvet-Project/velvet-server/internal/clientbundle/clientbundletest"
)

// withHeader replaces the header of a valid bundle and fixes the length prefix.
func withHeader(t *testing.T, valid, header []byte) []byte {
	t.Helper()
	oldLength := binary.BigEndian.Uint32(valid[4:8])
	out := append([]byte(clientbundle.Magic), 0, 0, 0, 0)
	binary.BigEndian.PutUint32(out[4:8], uint32(len(header)))
	out = append(out, header...)
	return append(out, valid[8+oldLength:]...)
}

func headerOf(valid []byte) []byte {
	return valid[8 : 8+binary.BigEndian.Uint32(valid[4:8])]
}

func reencodeHeaderWithSpaces(t *testing.T, valid []byte) []byte {
	t.Helper()
	var manifest clientbundle.Manifest
	if err := json.Unmarshal(headerOf(valid), &manifest); err != nil {
		t.Fatal(err)
	}
	indented, err := json.MarshalIndent(manifest, "", " ")
	if err != nil {
		t.Fatal(err)
	}
	return withHeader(t, valid, indented)
}

func withDuplicateSlugKey(t *testing.T, valid []byte) []byte {
	t.Helper()
	header := headerOf(valid)
	i := bytes.LastIndex(header, []byte(`"slug":`))
	spliced := append(append(append([]byte{}, header[:i]...), []byte(`"slug":"vr-hub",`)...), header[i:]...)
	return withHeader(t, valid, spliced)
}

func withExtraHeaderKey(t *testing.T, valid []byte) []byte {
	t.Helper()
	header := headerOf(valid)
	extra := append(bytes.TrimSuffix(append([]byte{}, header...), []byte("}")), []byte(`,"zzz":1}`)...)
	return withHeader(t, valid, extra)
}

func TestParseAcceptsTheDefaultBundle(t *testing.T) {
	bundle, err := clientbundle.Parse(clientbundletest.Bundle(t, clientbundletest.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	body, file, ok := bundle.FileByPath("app.js")
	if !ok || string(body) != "export {};" || file.ContentType != "text/javascript; charset=utf-8" {
		t.Fatalf("app.js: %q %#v %v", body, file, ok)
	}
	if again, _, ok := bundle.FileByHash(file.SHA256); !ok || string(again) != "export {};" {
		t.Fatal("lookup by hash failed")
	}
	if m := bundle.Manifest(); m.Slug != "vr-hub" || m.APIVersion != "v1" || m.Entry != "index.html" {
		t.Fatalf("manifest: %#v", m)
	}
}

func TestManifestReturnsACopy(t *testing.T) {
	bundle, err := clientbundle.Parse(clientbundletest.Bundle(t, clientbundletest.Options{}))
	if err != nil {
		t.Fatal(err)
	}
	bundle.Manifest().Files[0].Path = "changed.js"
	if _, _, ok := bundle.FileByPath("app.js"); !ok || bundle.Manifest().Files[0].Path != "app.js" {
		t.Fatal("manifest copy aliases the bundle")
	}
}

func TestParseRejects(t *testing.T) {
	base := func(o clientbundletest.Options) []byte { return clientbundletest.Bundle(t, o) }
	mutate := func(f func(*clientbundle.Manifest)) []byte { return base(clientbundletest.Options{Mutate: f}) }
	valid := base(clientbundletest.Options{})
	cases := map[string][]byte{
		"empty":          nil,
		"bad magic":      append([]byte("VCB2"), valid[4:]...),
		"short header":   append(append([]byte{}, valid[:4]...), 0, 0, 0, 1, '{'),
		"trailing byte":  append(append([]byte{}, valid...), 0),
		"truncated":      valid[:len(valid)-1],
		"tampered file":  base(clientbundletest.Options{Corrupt: true}),
		"non-canonical":  reencodeHeaderWithSpaces(t, valid),
		"duplicate key":  withDuplicateSlugKey(t, valid),
		"unknown key":    withExtraHeaderKey(t, valid),
		"contract":       mutate(func(m *clientbundle.Manifest) { m.Contract = "webxr-player-v2" }),
		"api version":    mutate(func(m *clientbundle.Manifest) { m.APIVersion = "1" }),
		"slug pattern":   mutate(func(m *clientbundle.Manifest) { m.Slug = "VR" }),
		"slug dash end":  mutate(func(m *clientbundle.Manifest) { m.Slug = "vr-" }),
		"slug reserved":  mutate(func(m *clientbundle.Manifest) { m.Slug = "deovr" }),
		"entry missing":  mutate(func(m *clientbundle.Manifest) { m.Entry = "missing.html" }),
		"entry not html": mutate(func(m *clientbundle.Manifest) { m.Entry = "app.js" }),
		"unsorted files": mutate(func(m *clientbundle.Manifest) { m.Files[0], m.Files[1] = m.Files[1], m.Files[0] }),
		"duplicate path": mutate(func(m *clientbundle.Manifest) { m.Files[1].Path = m.Files[0].Path }),
		"dot segment":    base(clientbundletest.Options{Files: map[string][]byte{"index.html": nil, "a/../b.js": nil}}),
		"hidden file":    base(clientbundletest.Options{Files: map[string][]byte{"index.html": nil, ".env.txt": nil}}),
		"bad extension":  base(clientbundletest.Options{Files: map[string][]byte{"index.html": nil, "run.sh": nil}}),
		"wrong type":     mutate(func(m *clientbundle.Manifest) { m.Files[0].ContentType = "text/plain" }),
		"uppercase hash": mutate(func(m *clientbundle.Manifest) { m.Files[0].SHA256 = strings.ToUpper(m.Files[0].SHA256) }),
		"no files":       mutate(func(m *clientbundle.Manifest) { m.Files = nil }),
		"long path":      base(clientbundletest.Options{Files: map[string][]byte{"index.html": nil, strings.Repeat("a/", 100) + "x.js": nil}}),
	}
	for name, data := range cases {
		if _, err := clientbundle.Parse(data); !errors.Is(err, clientbundle.ErrInvalid) {
			t.Errorf("%s: got %v, want ErrInvalid", name, err)
		}
	}
}

func TestParseRejectsTooManyFiles(t *testing.T) {
	files := map[string][]byte{"index.html": nil}
	for i := 0; i < clientbundle.MaxFiles; i++ {
		files[strings.Repeat("a", 1)+"/"+string(rune('a'+i/676%26))+string(rune('a'+i/26%26))+string(rune('a'+i%26))+".js"] = nil
	}
	if _, err := clientbundle.Parse(clientbundletest.Bundle(t, clientbundletest.Options{Files: files})); !errors.Is(err, clientbundle.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestParseRejectsOversizedFileClaim(t *testing.T) {
	data := clientbundletest.Bundle(t, clientbundletest.Options{Mutate: func(m *clientbundle.Manifest) {
		m.Files[0].Size = clientbundle.MaxFileBytes + 1
	}})
	if _, err := clientbundle.Parse(data); !errors.Is(err, clientbundle.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestParseRejectsTotalOverLimit(t *testing.T) {
	big := bytes.Repeat([]byte{'x'}, 11<<20)
	files := map[string][]byte{"index.html": big, "a.bin": big, "b.bin": big}
	if _, err := clientbundle.Parse(clientbundletest.Bundle(t, clientbundletest.Options{Files: files})); !errors.Is(err, clientbundle.ErrInvalid) {
		t.Fatalf("got %v, want ErrInvalid", err)
	}
}

func TestContentTypeFor(t *testing.T) {
	cases := map[string]string{
		"a.html": "text/html; charset=utf-8", "a.js": "text/javascript; charset=utf-8",
		"a.mjs": "text/javascript; charset=utf-8", "a.css": "text/css; charset=utf-8",
		"a.json": "application/json", "a.wasm": "application/wasm", "a.png": "image/png",
		"a.jpg": "image/jpeg", "a.JPG": "image/jpeg", "a.jpeg": "image/jpeg", "a.webp": "image/webp",
		"a.svg": "image/svg+xml", "a.ktx2": "image/ktx2", "a.glb": "model/gltf-binary",
		"a.gltf": "model/gltf+json", "a.woff2": "font/woff2", "a.txt": "text/plain; charset=utf-8",
		"a.bin": "application/octet-stream",
	}
	for name, want := range cases {
		if got, ok := clientbundle.ContentTypeFor(name); !ok || got != want {
			t.Errorf("%s: got %q %v, want %q", name, got, ok, want)
		}
	}
	for _, name := range []string{"run.sh", "noext", "a.html.exe"} {
		if _, ok := clientbundle.ContentTypeFor(name); ok {
			t.Errorf("%s: unexpectedly allowed", name)
		}
	}
}

func TestSupportedAPIVersion(t *testing.T) {
	if !clientbundle.SupportedAPIVersion("v1") || clientbundle.SupportedAPIVersion("v2") {
		t.Fatal("api version support is wrong")
	}
}
