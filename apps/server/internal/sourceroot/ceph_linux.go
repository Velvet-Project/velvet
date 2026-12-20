package sourceroot

import (
	"context"
	"log/slog"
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

// ScanReadAhead replaces automatic sequential read-ahead on a scanner's
// private Ceph descriptor. A mount can otherwise queue tens of MiB per
// reader even after the scanner yields. Fall back to the kernel policy if
// explicit advice is unavailable. This does not change other open files.
func ScanReadAhead(file *os.File) func(int64, int64) error {
	fd := int(file.Fd())
	if unix.Fadvise(fd, 0, 0, unix.FADV_RANDOM) != nil {
		return nil
	}
	return func(start, length int64) error {
		err := unix.Fadvise(fd, start, length, unix.FADV_WILLNEED)
		if err != nil {
			_ = unix.Fadvise(fd, 0, 0, unix.FADV_NORMAL)
		}
		return err
	}
}

// Limit blocked filesystem calls. A speculative open must leave at least
// one slot for the active player, even if the mount stops responding.
var activeHint = make(chan struct{}, 1)
var sharedHint = make(chan struct{}, 1)

func tryHintSlot(background bool) chan struct{} {
	if !background {
		select {
		case activeHint <- struct{}{}:
			return activeHint
		default:
		}
	}
	select {
	case sharedHint <- struct{}{}:
		return sharedHint
	default:
		return nil
	}
}

// HintCephPlayback opens a separate descriptor so random index reads do
// not change FFmpeg's sequential read-ahead policy. Call from a worker goroutine.
func HintCephPlayback(ctx context.Context, path string, expected os.FileInfo, background bool, hint func(*os.File)) {
	slot := tryHintSlot(background)
	if slot == nil {
		slog.Debug("playback hint skipped", "reason", "busy", "background", background)
		return
	}
	defer func() { <-slot }()
	withCephFile(ctx, path, expected, hint)
}

// Long-running streams never occupy either startup slot. Bound the number
// of private descriptors, including any stuck in an uninterruptible syscall.
var streamHints = make(chan struct{}, 2)

func FollowCephPlayback(ctx context.Context, path string, expected os.FileInfo, follow func(*os.File)) {
	select {
	case streamHints <- struct{}{}:
		defer func() { <-streamHints }()
		withCephFile(ctx, path, expected, follow)
	default:
	}
}

func withCephFile(ctx context.Context, path string, expected os.FileInfo, hint func(*os.File)) {
	if ctx.Err() != nil {
		return
	}
	f, err := os.OpenFile(path, os.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK, 0)
	if err != nil {
		return
	}
	defer f.Close()
	info, err := f.Stat()
	if err == nil && info.Mode().IsRegular() && os.SameFile(info, expected) && info.Size() == expected.Size() && info.ModTime().Equal(expected.ModTime()) && IsCephFile(f) && ctx.Err() == nil {
		_ = unix.Fadvise(int(f.Fd()), 0, 0, unix.FADV_RANDOM)
		hint(f)
	}
}

// AdvisePlaybackRange is only called on the private descriptor above.
func AdvisePlaybackRange(f *os.File, start, length int64) error {
	return unix.Fadvise(int(f.Fd()), start, length, unix.FADV_WILLNEED)
}
