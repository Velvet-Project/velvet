package pluginsources

import (
	"context"
	"errors"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
)

// bundleIndexName is the source index a bundle directory holds, in the same
// schema as a remote index. Its package URLs are file names beside it.
const bundleIndexName = "index.json"

// bundleFileName admits one plain file name: no separators, no leading dot,
// no scheme.
var bundleFileName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._+-]*$`)

// bundledSource reports the read-only source for the bundle directory. It
// exists only while the directory holds an index.
func (catalog *Catalog) bundledSource() (Source, bool) {
	if catalog.policy.BundledDir == "" {
		return Source{}, false
	}
	root, err := os.OpenRoot(catalog.policy.BundledDir)
	if err != nil {
		return Source{}, false
	}
	defer root.Close()
	if info, err := root.Stat(bundleIndexName); err != nil || !info.Mode().IsRegular() {
		return Source{}, false
	}
	dir, err := filepath.Abs(catalog.policy.BundledDir)
	if err != nil {
		return Source{}, false
	}
	location := url.URL{Scheme: "file", Path: filepath.ToSlash(filepath.Join(dir, bundleIndexName))}
	return Source{ID: BundledID, Name: BundledName, URL: location.String(), Enabled: true, Bundled: true}, true
}

// readBundle reads one file of the bundle directory, bounded by limit. The
// directory is opened as an os.Root, so neither the name nor a symlink can
// reach outside it.
func (catalog *Catalog) readBundle(ctx context.Context, name string, limit int64) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	if catalog.policy.BundledDir == "" || !bundleFileName.MatchString(name) {
		return nil, ErrInvalidSource
	}
	root, err := os.OpenRoot(catalog.policy.BundledDir)
	if err != nil {
		return nil, err
	}
	defer root.Close()
	file, err := root.Open(name)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	if info, err := file.Stat(); err != nil || !info.Mode().IsRegular() {
		return nil, errors.New("bundled plugin file is not a regular file")
	}
	bytes, err := io.ReadAll(io.LimitReader(file, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(bytes)) > limit {
		return nil, errors.New("bundled plugin file exceeds size limit")
	}
	return bytes, nil
}

// bundledIndex reads and validates the bundle index. Package URLs stay plain
// file names in the bundle directory.
func (catalog *Catalog) bundledIndex(ctx context.Context) (Index, error) {
	bytes, err := catalog.readBundle(ctx, bundleIndexName, MaxIndexBytes)
	if err != nil {
		return Index{}, err
	}
	index, err := parseIndex(bytes, func(reference string) (string, error) {
		if !bundleFileName.MatchString(reference) || reference == bundleIndexName {
			return "", ErrInvalidSource
		}
		return reference, nil
	})
	if err != nil {
		return Index{}, err
	}
	moveLegacyEntries(&index)
	// Bundled packages are official releases, so official revocations apply.
	return index, catalog.markRevoked(&index)
}
