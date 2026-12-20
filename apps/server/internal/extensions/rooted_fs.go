package extensions

import (
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"strings"
	"sync"

	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/sys"
)

// These implement the complete wazero v1.12.0 experimental FS/File interfaces.
// Keep the assertions (without embedding defaults) so an interface change needs
// an explicit confinement review. No operation falls back to a pathname mount.
var (
	_ wazerosys.FS   = (*rootedFS)(nil)
	_ wazerosys.File = (*rootedFile)(nil)
)

type rootedFS struct {
	documents *documentScope
	root      *os.Root
	quota     *storageQuota
}

// storageQuota charges a workspace's growth against the bytes the invocation
// may store, counted per name as publication counts them, so a runaway write
// fails when it happens rather than at publication. A nil quota is unlimited.
type storageQuota struct {
	mu          sync.Mutex
	used, limit int64
}

// reserve claims growth bytes, or refuses with EIO (wazero has no ENOSPC).
func (quota *storageQuota) reserve(growth int64) wazerosys.Errno {
	if quota == nil || growth <= 0 {
		return 0
	}
	quota.mu.Lock()
	defer quota.mu.Unlock()
	if growth > quota.limit-quota.used {
		return wazerosys.EIO
	}
	quota.used += growth
	return 0
}

// settle replaces a reservation with the change that actually happened.
func (quota *storageQuota) settle(reserved, actual int64) {
	if quota == nil {
		return
	}
	quota.mu.Lock()
	defer quota.mu.Unlock()
	quota.used = max(quota.used-max(reserved, 0)+actual, 0)
}

func openRootedFS(path string) (*rootedFS, error) {
	return openQuotaFS(path, 0)
}

// openQuotaFS mounts path with storage capped at limit bytes, counting what the
// workspace already holds; a limit of zero or less is unlimited.
func openQuotaFS(path string, limit int64) (*rootedFS, error) {
	if !rootedPlatformSupported {
		return nil, errors.New("confined extension filesystem is unsupported on this platform")
	}
	var quota *storageQuota
	if limit > 0 {
		used, err := ownedTreeSize(context.Background(), path, 1<<62)
		if err != nil {
			return nil, err
		}
		quota = &storageQuota{used: used, limit: limit}
	}
	root, err := os.OpenRoot(path)
	if err != nil {
		return nil, err
	}
	return &rootedFS{root: root, quota: quota}, nil
}

// regularSize is the size of name when it is a regular file, else zero.
func (f *rootedFS) regularSize(name string) int64 {
	if f.quota == nil {
		return 0
	}
	info, err := f.root.Lstat(name)
	if err != nil || !info.Mode().IsRegular() {
		return 0
	}
	return info.Size()
}

func (f *rootedFS) Close() error { return f.root.Close() }

// WASI supplies slash-separated names relative to this mount. Root is the
// security boundary; validation additionally refuses ambiguous host syntax.
func rootedName(name string) bool {
	return fs.ValidPath(name) && !strings.ContainsAny(name, "\\\x00:")
}

func (f *rootedFS) OpenFile(name string, flag wazerosys.Oflag, perm fs.FileMode) (wazerosys.File, wazerosys.Errno) {
	if name == "" {
		name = "."
	}
	if !rootedName(name) {
		return nil, wazerosys.EINVAL
	}
	if !f.documents.visible(name) {
		return nil, wazerosys.ENOENT
	}
	if d := f.documents; d != nil {
		if d.Directories[name] != nil {
			if flag&(wazerosys.O_CREAT|wazerosys.O_TRUNC|wazerosys.O_WRONLY|wazerosys.O_RDWR) != 0 {
				return nil, wazerosys.ENOTSUP
			}
		} else if key, _ := d.access(name); len(key) > 0 && (flag&(wazerosys.O_APPEND|wazerosys.O_RDWR) != 0 ||
			flag&(wazerosys.O_CREAT|wazerosys.O_TRUNC) != 0 && (flag&wazerosys.O_WRONLY == 0 || flag&wazerosys.O_TRUNC == 0)) {
			return nil, wazerosys.ENOTSUP
		}
		flag |= wazerosys.O_NOFOLLOW
	}
	hostFlags, errno := rootedOpenFlags(flag)
	if errno != 0 {
		return nil, errno
	}
	truncated := int64(0)
	if flag&wazerosys.O_TRUNC != 0 {
		truncated = f.regularSize(name)
	}
	file, err := rootedOpenFile(f.root, name, hostFlags, perm.Perm(), flag&wazerosys.O_NOFOLLOW != 0)
	if err != nil {
		return nil, wazerosys.UnwrapOSError(err)
	}
	f.quota.settle(0, -truncated)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, wazerosys.UnwrapOSError(err)
	}
	if !info.Mode().IsRegular() && !info.IsDir() {
		_ = file.Close()
		return nil, wazerosys.ENOTSUP
	}
	if flag&wazerosys.O_DIRECTORY != 0 && !info.IsDir() {
		_ = file.Close()
		return nil, wazerosys.ENOTDIR
	}
	opened := &rootedFile{file: file, appendMode: flag&wazerosys.O_APPEND != 0, quota: f.quota}
	if d := f.documents; d != nil {
		if info.IsDir() != (d.Directories[name] != nil) {
			file.Close()
			return nil, wazerosys.ENOTSUP
		}
		opened.visible = d.Directories[name]
		if key, _ := d.access(name); len(key) > 0 {
			return f.document(opened, name, flag)
		}
	}
	return opened, 0
}

func (f *rootedFS) Lstat(name string) (sys.Stat_t, wazerosys.Errno) {
	if !rootedName(name) {
		return sys.Stat_t{}, wazerosys.EINVAL
	}
	if !f.documents.visible(name) {
		return sys.Stat_t{}, wazerosys.ENOENT
	}
	info, err := f.root.Lstat(name)
	st, errno := rootedStat(info, err)
	return f.documents.stat(name, st, errno)
}
func (f *rootedFS) Stat(name string) (sys.Stat_t, wazerosys.Errno) {
	if !rootedName(name) {
		return sys.Stat_t{}, wazerosys.EINVAL
	}
	if !f.documents.visible(name) {
		return sys.Stat_t{}, wazerosys.ENOENT
	}
	info, err := f.root.Stat(name)
	st, errno := rootedStat(info, err)
	return f.documents.stat(name, st, errno)
}
func rootedStat(info fs.FileInfo, err error) (sys.Stat_t, wazerosys.Errno) {
	if err != nil {
		return sys.Stat_t{}, wazerosys.UnwrapOSError(err)
	}
	return sys.NewStat_t(info), 0
}
func (f *rootedFS) Mkdir(name string, perm fs.FileMode) wazerosys.Errno {
	if !rootedName(name) {
		return wazerosys.EINVAL
	}
	if f.documents != nil && f.documents.Directories[name] == nil {
		return wazerosys.ENOTSUP
	}
	return wazerosys.UnwrapOSError(f.root.Mkdir(name, perm.Perm()))
}
func (f *rootedFS) Chmod(name string, perm fs.FileMode) wazerosys.Errno {
	if f.documents != nil {
		return wazerosys.ENOTSUP
	}
	file, errno := f.OpenFile(name, wazerosys.O_RDONLY, 0)
	if errno != 0 {
		return errno
	}
	defer file.Close()
	return wazerosys.UnwrapOSError(file.(*rootedFile).file.Chmod(perm.Perm()))
}
func (f *rootedFS) Rename(from, to string) wazerosys.Errno {
	if d := f.documents; d != nil && (from != to+".tmp" || !d.visible(from) || !d.visible(to) || d.Directories[to] != nil) {
		return wazerosys.ENOTSUP
	}
	if !rootedName(from) || !rootedName(to) {
		return wazerosys.EINVAL
	}
	replaced := f.regularSize(to)
	if from == to {
		replaced = 0
	}
	errno := wazerosys.UnwrapOSError(f.root.Rename(from, to))
	if errno == 0 {
		f.quota.settle(0, -replaced)
	}
	return errno
}
func (f *rootedFS) Rmdir(name string) wazerosys.Errno  { return f.remove(name, true) }
func (f *rootedFS) Unlink(name string) wazerosys.Errno { return f.remove(name, false) }
func (f *rootedFS) remove(name string, directory bool) wazerosys.Errno {
	if !rootedName(name) {
		return wazerosys.EINVAL
	}
	if d := f.documents; d != nil && (directory || !d.visible(name) || d.Directories[name] != nil) {
		return wazerosys.ENOENT
	}
	removed := f.regularSize(name)
	errno := wazerosys.UnwrapOSError(rootedRemove(f.root, name, directory))
	if errno == 0 {
		f.quota.settle(0, -removed)
	}
	return errno
}
func (f *rootedFS) Link(from, to string) wazerosys.Errno {
	if f.documents != nil {
		return wazerosys.ENOTSUP
	}
	if !rootedName(from) || !rootedName(to) {
		return wazerosys.EINVAL
	}
	// Publication copies each name, so a new link costs its size.
	size := f.regularSize(from)
	if errno := f.quota.reserve(size); errno != 0 {
		return errno
	}
	errno := wazerosys.UnwrapOSError(f.root.Link(from, to))
	if errno != 0 {
		f.quota.settle(size, 0)
	}
	return errno
}
func (f *rootedFS) Symlink(target, name string) wazerosys.Errno {
	if f.documents != nil {
		return wazerosys.ENOTSUP
	}
	// Relative targets may contain ..; Root denies an escaping dereference.
	if !rootedName(name) || target == "" || strings.HasPrefix(target, "/") || strings.ContainsAny(target, "\\\x00:") {
		return wazerosys.EINVAL
	}
	return wazerosys.UnwrapOSError(f.root.Symlink(target, name))
}
func (f *rootedFS) Readlink(name string) (string, wazerosys.Errno) {
	if f.documents != nil {
		return "", wazerosys.ENOTSUP
	}
	if !rootedName(name) {
		return "", wazerosys.EINVAL
	}
	target, err := f.root.Readlink(name)
	return target, wazerosys.UnwrapOSError(err)
}

// Timestamp mutation is deliberately unsupported until it can be implemented
// through the retained descriptor at the precision WASI requires on each host.
func (f *rootedFS) Utimens(string, int64, int64) wazerosys.Errno { return wazerosys.ENOSYS }

type rootedFile struct {
	visible    map[string]bool
	file       *os.File
	appendMode bool
	quota      *storageQuota
}

// growTo runs write, which may extend the file to end, within the quota.
func (f *rootedFile) growTo(end func(size int64) (int64, error), write func() (int, wazerosys.Errno)) (int, wazerosys.Errno) {
	if f.quota == nil {
		return write()
	}
	before, err := f.file.Stat()
	if err != nil {
		return 0, wazerosys.UnwrapOSError(err)
	}
	target, err := end(before.Size())
	if err != nil {
		return 0, wazerosys.UnwrapOSError(err)
	}
	growth := target - before.Size()
	if errno := f.quota.reserve(growth); errno != 0 {
		return 0, errno
	}
	n, errno := write()
	actual := growth
	if after, err := f.file.Stat(); err == nil {
		actual = after.Size() - before.Size()
	}
	f.quota.settle(growth, actual)
	return n, errno
}

// wasiFileOffset is an alias: wazero's Seek has an Errno result, intentionally
// differing from io.Seeker. The alias also distinguishes this ABI method for
// go vet's stdmethods check, without changing the interface's int64 parameter.
type wasiFileOffset = int64

func (f *rootedFile) Stat() (sys.Stat_t, wazerosys.Errno) {
	info, err := f.file.Stat()
	return rootedStat(info, err)
}
func (f *rootedFile) Dev() (uint64, wazerosys.Errno)    { st, err := f.Stat(); return st.Dev, err }
func (f *rootedFile) Ino() (sys.Inode, wazerosys.Errno) { st, err := f.Stat(); return st.Ino, err }
func (f *rootedFile) IsDir() (bool, wazerosys.Errno) {
	st, err := f.Stat()
	return st.Mode.IsDir(), err
}
func (f *rootedFile) IsAppend() bool { return f.appendMode }
func (f *rootedFile) SetAppend(enable bool) wazerosys.Errno {
	if isDir, errno := f.IsDir(); errno != 0 {
		return errno
	} else if isDir {
		return wazerosys.EISDIR
	}
	if errno := rootedSetAppend(f.file, enable); errno != 0 {
		return errno
	}
	f.appendMode = enable
	return 0
}
func (f *rootedFile) Read(buf []byte) (int, wazerosys.Errno) {
	n, err := f.file.Read(buf)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *rootedFile) Pread(buf []byte, off int64) (int, wazerosys.Errno) {
	n, err := f.file.ReadAt(buf, off)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *rootedFile) Seek(off wasiFileOffset, whence int) (int64, wazerosys.Errno) {
	if isDir, errno := f.IsDir(); errno != 0 {
		return 0, errno
	} else if isDir && (off != 0 || whence != io.SeekStart) {
		return 0, wazerosys.EINVAL
	}
	n, err := f.file.Seek(off, whence)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *rootedFile) Readdir(n int) ([]wazerosys.Dirent, wazerosys.Errno) {
	if isDir, errno := f.IsDir(); errno != 0 {
		return nil, errno
	} else if !isDir {
		return nil, wazerosys.EBADF
	}
	// ReadDir obtains names/types from the open directory, without resolving
	// child names through os.File.Name (which may have been renamed).
	entries, err := f.file.ReadDir(n)
	if f.visible != nil {
		for {
			filtered := entries[:0]
			for _, entry := range entries {
				if f.visible[entry.Name()] {
					filtered = append(filtered, entry)
				}
			}
			if len(filtered) > 0 || err != nil || n <= 0 || len(entries) == 0 {
				entries = filtered
				break
			}
			entries, err = f.file.ReadDir(n)
		}
	}
	dirents := make([]wazerosys.Dirent, len(entries))
	for i, entry := range entries {
		dirents[i] = wazerosys.Dirent{Name: entry.Name(), Type: entry.Type()}
	}
	return dirents, wazerosys.UnwrapOSError(err)
}
func (f *rootedFile) Write(buf []byte) (int, wazerosys.Errno) {
	return f.growTo(func(size int64) (int64, error) {
		if f.appendMode {
			return size + int64(len(buf)), nil
		}
		offset, err := f.file.Seek(0, io.SeekCurrent)
		return max(size, offset+int64(len(buf))), err
	}, func() (int, wazerosys.Errno) {
		n, err := f.file.Write(buf)
		return n, wazerosys.UnwrapOSError(err)
	})
}
func (f *rootedFile) Pwrite(buf []byte, off int64) (int, wazerosys.Errno) {
	if f.appendMode {
		return 0, wazerosys.EINVAL
	}
	return f.growTo(func(size int64) (int64, error) { return max(size, off+int64(len(buf))), nil },
		func() (int, wazerosys.Errno) { return rootedPwrite(f.file, buf, off) })
}
func (f *rootedFile) Truncate(size int64) wazerosys.Errno {
	_, errno := f.growTo(func(int64) (int64, error) { return size, nil }, func() (int, wazerosys.Errno) {
		return 0, wazerosys.UnwrapOSError(f.file.Truncate(size))
	})
	return errno
}
func (f *rootedFile) Sync() wazerosys.Errno                { return wazerosys.UnwrapOSError(f.file.Sync()) }
func (f *rootedFile) Datasync() wazerosys.Errno            { return f.Sync() }
func (f *rootedFile) Utimens(int64, int64) wazerosys.Errno { return wazerosys.ENOSYS }
func (f *rootedFile) Close() wazerosys.Errno               { return wazerosys.UnwrapOSError(f.file.Close()) }
