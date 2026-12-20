package sourceroot

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// RegularFile fast-paths a plain, link-free source in one kernel path walk.
// Never clean either argument before lookup. A miss (including an unsupported
// kernel or a symlink anywhere in the path) requires normal confined resolution.
func RegularFile(locator, relative string) (string, os.FileInfo) {
	if !filepath.IsLocal(relative) || filepath.Clean(relative) != relative ||
		!Resolved(locator) || filepath.Clean(locator) != locator {
		return "", nil
	}
	path, err := Path(locator, relative)
	if err != nil {
		return "", nil
	}
	fd, err := unix.Openat2(unix.AT_FDCWD, path, &unix.OpenHow{
		Flags: unix.O_PATH | unix.O_CLOEXEC, Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if err != nil {
		return "", nil
	}
	f := os.NewFile(uintptr(fd), path)
	defer f.Close()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return "", nil
	}
	return path, info
}
