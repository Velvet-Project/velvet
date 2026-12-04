// Package clientbundletest builds client bundles and packages for tests.
package clientbundletest

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"sort"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/clientbundle"
)

// Options tunes a built bundle; zero values pick a valid default.
type Options struct {
	Slug, APIVersion, Entry string
	Files                   map[string][]byte
	// Corrupt flips the last byte of the first file after hashing.
	Corrupt bool
	// Mutate edits the manifest just before it is encoded.
	Mutate func(*clientbundle.Manifest)
}

// Bundle returns the bytes of a client bundle.
func Bundle(t testing.TB, o Options) []byte {
	t.Helper()
	if o.Slug == "" {
		o.Slug = "vr-hub"
	}
	if o.APIVersion == "" {
		o.APIVersion = "v1"
	}
	if o.Entry == "" {
		o.Entry = "index.html"
	}
	if o.Files == nil {
		o.Files = map[string][]byte{
			"index.html": []byte(`<!doctype html><title>Hub</title><script type="module" src="app.js"></script>`),
			"app.js":     []byte(`export {};`),
		}
	}
	paths := make([]string, 0, len(o.Files))
	for p := range o.Files {
		paths = append(paths, p)
	}
	sort.Strings(paths)
	manifest := clientbundle.Manifest{APIVersion: o.APIVersion, Contract: clientbundle.Contract, Entry: o.Entry, Slug: o.Slug}
	var body []byte
	firstStart, firstEnd := 0, 0
	for i, p := range paths {
		content := o.Files[p]
		contentType, ok := clientbundle.ContentTypeFor(p)
		if !ok {
			contentType = "application/octet-stream"
		}
		sum := sha256.Sum256(content)
		manifest.Files = append(manifest.Files, clientbundle.File{ContentType: contentType, Path: p,
			SHA256: hex.EncodeToString(sum[:]), Size: int64(len(content))})
		if i == 0 {
			firstStart, firstEnd = len(body), len(body)+len(content)
		}
		body = append(body, content...)
	}
	if o.Corrupt && firstEnd > firstStart {
		body[firstEnd-1] ^= 0xff
	}
	if o.Mutate != nil {
		o.Mutate(&manifest)
	}
	var header bytes.Buffer
	encoder := json.NewEncoder(&header)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(manifest); err != nil {
		t.Fatal(err)
	}
	headerBytes := bytes.TrimSuffix(header.Bytes(), []byte("\n"))
	out := append([]byte(clientbundle.Magic), 0, 0, 0, 0)
	binary.BigEndian.PutUint32(out[4:8], uint32(len(headerBytes)))
	out = append(out, headerBytes...)
	return append(out, body...)
}

// Package wraps a bundle in a .vpkg envelope with a Contract B manifest and a valid digest.
func Package(t testing.TB, id, version string, bundle []byte) []byte {
	t.Helper()
	manifest, err := json.Marshal(map[string]any{"id": id, "name": "Velvet VR Hub", "version": version,
		"contractRange": clientbundle.Contract, "distribution": "client-plugin", "executable": "client.bundle"})
	if err != nil {
		t.Fatal(err)
	}
	hash := sha256.New()
	hash.Write(manifest)
	hash.Write([]byte{0})
	hash.Write(bundle)
	envelope, err := json.Marshal(struct {
		Manifest   json.RawMessage `json:"manifest"`
		Executable string          `json:"executable"`
		Digest     string          `json:"digest"`
	}{manifest, base64.StdEncoding.EncodeToString(bundle), hex.EncodeToString(hash.Sum(nil))})
	if err != nil {
		t.Fatal(err)
	}
	return envelope
}
