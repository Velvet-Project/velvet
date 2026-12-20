package extensions

import (
	"bytes"
	"io"
	"path"
	"strings"

	wazerosys "github.com/tetratelabs/wazero/experimental/sys"
	"github.com/tetratelabs/wazero/sys"
)

// documentScope is a per-invocation allowlist supplied outside guest stdin.
// Missing entries are denied, including metadata and directory operations.
// A nil key grants only an explicitly identified public metadata file.
type documentScope struct {
	Directories map[string]map[string]bool
	Keys        map[string][]byte
	failed      bool
}

func newDocumentScope() *documentScope {
	return &documentScope{Directories: map[string]map[string]bool{".": {}}, Keys: make(map[string][]byte)}
}
func (d *documentScope) directory(name string) {
	d.Directories["."][name] = true
	d.Directories[name] = map[string]bool{}
}
func (d *documentScope) grant(name string, key []byte) {
	d.Keys[name] = key
	names := d.Directories[path.Dir(name)]
	names[path.Base(name)] = true
	names[path.Base(name)+".tmp"] = true
}
func (d *documentScope) access(name string) ([]byte, bool) {
	key, ok := d.Keys[strings.TrimSuffix(name, ".tmp")]
	return key, ok
}
func (d *documentScope) visible(name string) bool {
	if d == nil || d.Directories[name] != nil {
		return true
	}
	_, ok := d.access(name)
	return ok
}
func (d *documentScope) stat(name string, st sys.Stat_t, errno wazerosys.Errno) (sys.Stat_t, wazerosys.Errno) {
	if d != nil && errno == 0 {
		if key, _ := d.access(name); len(key) > 0 && st.Mode.IsRegular() {
			st.Size = max(0, st.Size-recordOverhead)
		}
	}
	return st, errno
}

// The document contract writes whole documents by truncating a file, syncing it, then
// renaming its .tmp sibling. Never send plaintext to a host file, including
// the disposable working tree. Unsupported mutations fail closed.
type documentFile struct {
	*rootedFile
	key      []byte
	name     string
	reader   *bytes.Reader
	writing  bool
	plain    []byte
	scope    *documentScope
	dirty    bool
	reserved int64 // buffered growth not yet charged to the underlying file
}

func (f *rootedFS) document(file *rootedFile, name string, flag wazerosys.Oflag) (wazerosys.File, wazerosys.Errno) {
	key, _ := f.documents.access(name)
	doc := &documentFile{rootedFile: file, key: key, scope: f.documents, name: strings.TrimSuffix(name, ".tmp")}
	if flag&(wazerosys.O_APPEND|wazerosys.O_RDWR) != 0 {
		file.Close()
		return nil, wazerosys.ENOTSUP
	}
	if flag&wazerosys.O_WRONLY != 0 {
		// A non-truncating writable open is for fsync only.
		doc.writing = flag&wazerosys.O_TRUNC != 0
		doc.dirty = doc.writing
		if doc.writing {
			if errno := file.quota.reserve(recordOverhead); errno != 0 {
				file.Close()
				doc.scope.failed = true
				return nil, errno
			}
			doc.reserved = recordOverhead
		}
		return doc, 0
	}
	raw, err := io.ReadAll(file.file)
	if err == nil {
		var plain []byte
		plain, err = openDocument(key, doc.name, raw)
		if err == nil {
			doc.reader = bytes.NewReader(plain)
			return doc, 0
		}
	}
	file.Close()
	return nil, wazerosys.EIO
}
func (f *documentFile) Stat() (sys.Stat_t, wazerosys.Errno) {
	st, err := f.rootedFile.Stat()
	if f.reader != nil {
		st.Size = f.reader.Size()
	} else if f.writing {
		st.Size = int64(len(f.plain))
	} else {
		st.Size = max(0, st.Size-recordOverhead)
	}
	return st, err
}
func (f *documentFile) Read(buf []byte) (int, wazerosys.Errno) {
	if f.reader == nil {
		return 0, wazerosys.EBADF
	}
	n, err := f.reader.Read(buf)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *documentFile) Pread(buf []byte, off int64) (int, wazerosys.Errno) {
	if f.reader == nil {
		return 0, wazerosys.EBADF
	}
	n, err := f.reader.ReadAt(buf, off)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *documentFile) Seek(off wasiFileOffset, whence int) (int64, wazerosys.Errno) {
	if f.reader == nil {
		return 0, wazerosys.ENOTSUP
	}
	n, err := f.reader.Seek(off, whence)
	return n, wazerosys.UnwrapOSError(err)
}
func (f *documentFile) Write(buf []byte) (int, wazerosys.Errno) {
	if !f.writing {
		return 0, wazerosys.EBADF
	}
	growth := int64(len(buf))
	if errno := f.quota.reserve(growth); errno != 0 {
		f.scope.failed = true
		return 0, errno
	}
	f.reserved += growth
	f.plain = append(f.plain, buf...)
	f.dirty = true
	return len(buf), 0
}
func (f *documentFile) flush() wazerosys.Errno {
	if !f.dirty {
		return 0
	}
	// Transfer the reservation to Pwrite, which checks actual on-disk growth.
	f.quota.settle(f.reserved, 0)
	f.reserved = 0
	if f.scope.failed {
		return wazerosys.EIO
	}
	sealed, err := sealDocument(f.key, f.name, f.plain)
	if err == nil {
		if n, errno := f.rootedFile.Pwrite(sealed, 0); errno == 0 && n == len(sealed) {
			f.dirty = false
			return 0
		}
	}
	f.scope.failed = true
	return wazerosys.EIO
}
func (f *documentFile) Sync() wazerosys.Errno {
	if errno := f.flush(); errno != 0 {
		return errno
	}
	return f.rootedFile.Sync()
}
func (f *documentFile) Datasync() wazerosys.Errno { return f.Sync() }
func (f *documentFile) Close() wazerosys.Errno {
	errno := f.flush()
	closed := f.rootedFile.Close()
	if errno != 0 {
		return errno
	}
	return closed
}
func (*documentFile) Pwrite([]byte, int64) (int, wazerosys.Errno) { return 0, wazerosys.ENOTSUP }
func (*documentFile) Truncate(int64) wazerosys.Errno              { return wazerosys.ENOTSUP }
func (*documentFile) SetAppend(bool) wazerosys.Errno              { return wazerosys.ENOTSUP }
