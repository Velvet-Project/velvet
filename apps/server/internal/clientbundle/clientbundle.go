// Package clientbundle reads the verified file bundle of a client plugin.
package clientbundle

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strings"
)

const (
	Magic          = "VCB1"
	Contract       = "webxr-player-v1"
	MaxHeaderBytes = 1 << 20
	MaxFileBytes   = 16 << 20
	MaxTotalBytes  = 32 << 20
	MaxFiles       = 2000
)

var (
	SupportedAPIVersions = []string{"v1"}
	ReservedSlugs        = []string{"admin", "api", "apps", "assets", "auth", "bigscreen", "deovr", "emby",
		"heresphere", "hub", "jellyfin", "media", "settings", "tv", "vr", "vr-landing"}
	ErrInvalid = errors.New("client bundle is invalid")
)

var (
	slugPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{1,31}$`)
	apiVersionPattern = regexp.MustCompile(`^v[1-9][0-9]{0,2}$`)
	pathPattern       = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}(/[A-Za-z0-9][A-Za-z0-9._-]{0,99})*$`)
	hashPattern       = regexp.MustCompile(`^[0-9a-f]{64}$`)
)

// contentTypes is Contract A's extension table; no other extension is allowed.
var contentTypes = map[string]string{
	".html": "text/html; charset=utf-8", ".js": "text/javascript; charset=utf-8",
	".mjs": "text/javascript; charset=utf-8", ".css": "text/css; charset=utf-8",
	".json": "application/json", ".wasm": "application/wasm", ".png": "image/png",
	".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".webp": "image/webp", ".svg": "image/svg+xml",
	".ktx2": "image/ktx2", ".glb": "model/gltf-binary", ".gltf": "model/gltf+json",
	".woff2": "font/woff2", ".txt": "text/plain; charset=utf-8", ".bin": "application/octet-stream",
}

// ContentTypeFor returns the allowed content type for a file name's extension.
func ContentTypeFor(name string) (string, bool) {
	contentType, ok := contentTypes[strings.ToLower(path.Ext(name))]
	return contentType, ok
}

// SupportedAPIVersion reports whether Core serves the given client API version.
func SupportedAPIVersion(version string) bool { return slices.Contains(SupportedAPIVersions, version) }

// File describes one bundled file; fields are declared in JSON key order.
type File struct {
	ContentType string `json:"contentType"`
	Path        string `json:"path"`
	SHA256      string `json:"sha256"`
	Size        int64  `json:"size"`
}

// Manifest is the bundle header; fields are declared in JSON key order so encoding stays canonical.
type Manifest struct {
	APIVersion string `json:"apiVersion"`
	Contract   string `json:"contract"`
	Entry      string `json:"entry"`
	Files      []File `json:"files"`
	Slug       string `json:"slug"`
}

type span struct{ start, end uint64 }

// Bundle is a parsed bundle whose every file matched its header hash.
type Bundle struct {
	manifest Manifest
	data     []byte
	files    map[string]File
	spans    map[string]span
	byHash   map[string]string
}

func invalid(reason string) error { return fmt.Errorf("%w: %s", ErrInvalid, reason) }

// Parse checks the whole bundle: layout, canonical header, rules and every file hash.
func Parse(data []byte) (*Bundle, error) {
	if len(data) < 8 || string(data[:4]) != Magic {
		return nil, invalid("magic")
	}
	headerLength := uint64(binary.BigEndian.Uint32(data[4:8]))
	if headerLength < 2 || headerLength > MaxHeaderBytes || uint64(len(data)) < 8+headerLength {
		return nil, invalid("header length")
	}
	header := data[8 : 8+headerLength]
	var manifest Manifest
	decoder := json.NewDecoder(bytes.NewReader(header))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&manifest); err != nil {
		return nil, invalid("header json")
	}
	// Byte equality with the canonical form also rejects duplicate and reordered keys.
	if canonical, err := canonicalJSON(manifest); err != nil || !bytes.Equal(canonical, header) {
		return nil, invalid("header is not canonical")
	}
	if err := manifest.validate(); err != nil {
		return nil, err
	}
	bundle := &Bundle{manifest: manifest, data: data, files: make(map[string]File, len(manifest.Files)),
		spans: make(map[string]span, len(manifest.Files)), byHash: make(map[string]string, len(manifest.Files))}
	offset := 8 + headerLength
	for _, file := range manifest.Files {
		end := offset + uint64(file.Size)
		if end > uint64(len(data)) {
			return nil, invalid("truncated")
		}
		sum := sha256.Sum256(data[offset:end])
		if hex.EncodeToString(sum[:]) != file.SHA256 {
			return nil, invalid("hash mismatch")
		}
		bundle.files[file.Path], bundle.spans[file.Path] = file, span{offset, end}
		if _, seen := bundle.byHash[file.SHA256]; !seen {
			bundle.byHash[file.SHA256] = file.Path
		}
		offset = end
	}
	if offset != uint64(len(data)) {
		return nil, invalid("trailing bytes")
	}
	return bundle, nil
}

func (manifest Manifest) validate() error {
	if manifest.Contract != Contract || !apiVersionPattern.MatchString(manifest.APIVersion) {
		return invalid("contract or api version")
	}
	if !slugPattern.MatchString(manifest.Slug) || strings.HasSuffix(manifest.Slug, "-") ||
		slices.Contains(ReservedSlugs, manifest.Slug) {
		return invalid("slug")
	}
	if len(manifest.Files) < 1 || len(manifest.Files) > MaxFiles {
		return invalid("file count")
	}
	var total int64
	entryListed := false
	for i, file := range manifest.Files {
		// The pattern's leading character class already rules out "." and ".." segments.
		if len(file.Path) > 200 || !pathPattern.MatchString(file.Path) {
			return invalid("path")
		}
		if i > 0 && manifest.Files[i-1].Path >= file.Path {
			return invalid("files are not sorted and unique")
		}
		if contentType, ok := ContentTypeFor(file.Path); !ok || contentType != file.ContentType {
			return invalid("content type")
		}
		if !hashPattern.MatchString(file.SHA256) || file.Size < 0 || file.Size > MaxFileBytes {
			return invalid("hash or size")
		}
		total += file.Size
		entryListed = entryListed || file.Path == manifest.Entry
	}
	if total > MaxTotalBytes {
		return invalid("total size")
	}
	if !entryListed || !strings.HasSuffix(manifest.Entry, ".html") {
		return invalid("entry")
	}
	return nil
}

// canonicalJSON is the header form Node's canonical writer produces: sorted keys, no spaces, no HTML escaping.
func canonicalJSON(manifest Manifest) ([]byte, error) {
	var buffer bytes.Buffer
	encoder := json.NewEncoder(&buffer)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(manifest); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buffer.Bytes(), []byte("\n")), nil
}

// Manifest returns a copy of the bundle's manifest.
func (bundle *Bundle) Manifest() Manifest {
	manifest := bundle.manifest
	manifest.Files = slices.Clone(manifest.Files)
	return manifest
}

// FileByPath returns a file's bytes (a sub-slice callers must not modify) and its entry.
func (bundle *Bundle) FileByPath(p string) ([]byte, File, bool) {
	file, ok := bundle.files[p]
	if !ok {
		return nil, File{}, false
	}
	s := bundle.spans[p]
	return bundle.data[s.start:s.end], file, true
}

// FileByHash returns the first file with the given SHA-256 (lowercase hex).
func (bundle *Bundle) FileByHash(sum string) ([]byte, File, bool) {
	p, ok := bundle.byHash[sum]
	if !ok {
		return nil, File{}, false
	}
	return bundle.FileByPath(p)
}
