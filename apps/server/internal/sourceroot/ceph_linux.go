package sourceroot

import (
	"context"
	"os"

	"golang.org/x/sys/unix"
)

// IsCephPath identifies background jobs reading from Ceph rather than a local snapshot.
func IsCephPath(path string) bool {
	var stat unix.Statfs_t
	return unix.Statfs(path, &stat) == nil && stat.Type == unix.CEPH_SUPER_MAGIC
}

// IsCephFile checks the open file even if the path has since changed.
func IsCephFile(file *os.File) bool {
	var stat unix.Statfs_t
	return unix.Fstatfs(int(file.Fd()), &stat) == nil && stat.Type == unix.CEPH_SUPER_MAGIC
}

// Bound outstanding opens even when the mount is unresponsive.
var hints = make(chan struct{}, 2)

// HintCephHeader overlaps the first source read with FFmpeg initialization.
// Only advise the kernel about the verified file. Playback never waits for a hint.
func HintCephHeader(ctx context.Context, path string, expected os.FileInfo) {
	select {
	case hints <- struct{}{}:
	default:
		return
	}
	go func() {
		defer func() { <-hints }()
		f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
		if err != nil {
			return
		}
		defer f.Close()
		info, err := f.Stat()
		if err == nil && info.Mode().IsRegular() && os.SameFile(info, expected) && IsCephFile(f) && ctx.Err() == nil {
			// Cover large MP4 sample tables without requesting the mount’s full read-ahead.
			_ = unix.Fadvise(int(f.Fd()), 0, 2<<20, unix.FADV_WILLNEED)
		}
	}()
}
