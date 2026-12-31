package generatedassets

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// ScanSnapshots hands a short-lived private copy from Ceph verification to
// fingerprinting. It never replaces a source or publishes media. Writing,
// waiting and leased files all count against the same byte and file limits.
type ScanSnapshots struct {
	root     string
	limit    int64
	busy     func() bool
	mu       sync.Mutex
	reserved int64
	count    int
	ready    map[string]*scanCopy
	closed   bool
	// After an unclaimed copy expires, try just one file per interval
	// until a fingerprint job proves it can consume the copies again.
	backoff time.Duration
	retryAt time.Time
}

func NewScanSnapshots(root string, limit int64, busy func() bool) *ScanSnapshots {
	if busy == nil {
		busy = func() bool { return false }
	}
	return &ScanSnapshots{root: root, limit: limit, busy: busy, ready: make(map[string]*scanCopy)}
}

type scanCopy struct {
	owner   *ScanSnapshots
	source  os.FileInfo
	file    *os.File
	written int64
	timer   *time.Timer
}

// Begin never waits for another copy or the on-demand proof slot. A nil
// writer means the scanner should continue as usual.
func (s *ScanSnapshots) Begin(source os.FileInfo) (io.Writer, func(string)) {
	if s == nil || s.root == "" || !source.Mode().IsRegular() || source.Size() <= 0 || source.Size() > s.limit || s.busy() {
		return nil, nil
	}
	s.mu.Lock()
	waiting := s.backoff > 0 && (s.count > 0 || time.Now().Before(s.retryAt))
	if s.closed || waiting || s.count >= 2 || s.reserved > s.limit-source.Size() {
		s.mu.Unlock()
		return nil, nil
	}
	s.count++
	s.reserved += source.Size()
	s.mu.Unlock()

	c := &scanCopy{owner: s, source: source}
	area, err := stagingAreaForRoot(s.root)
	if err == nil {
		var dir string
		dir, err = area.processDir()
		if err == nil && !sourceroot.IsCephPath(dir) && c.room(dir) {
			c.file, _ = createSnapshotFile(dir, filepath.Ext(source.Name()))
		}
	}
	if c.file == nil {
		c.release()
		return nil, nil
	}
	return c, c.finish
}

func (c *scanCopy) room(dir string) bool {
	free, total, err := stagingFreeSpace(dir)
	// Leave the normal reserve plus room for a separate on-demand proof.
	return err == nil && free > stagingMargin(total)+uint64(c.owner.limit)+uint64(c.source.Size()-c.written)
}

// Write is an optional side effect of hashing. A full disk, a changed size
// or new playback must never fail or restart the authoritative hash.
func (c *scanCopy) Write(p []byte) (int, error) {
	if c.file == nil {
		return len(p), nil
	}
	end := c.written + int64(len(p))
	const checkInterval = 64 << 20
	check := end/checkInterval != c.written/checkInterval
	if end <= c.source.Size() && (!check || (!c.owner.busy() && c.room(filepath.Dir(c.file.Name())))) {
		if n, err := c.file.Write(p); err == nil && n == len(p) {
			c.written = end
			return n, nil
		}
	}
	_ = c.file.Close()
	c.release()
	c.file = nil
	return len(p), nil
}

func (c *scanCopy) release() {
	if c.file != nil {
		if err := os.Remove(c.file.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
			// Do not spend the reservation again if the bytes remain.
			slog.Warn("could not remove scan snapshot")
			return
		}
	}
	s := c.owner
	s.mu.Lock()
	s.count--
	s.reserved -= c.source.Size()
	s.mu.Unlock()
}

func (c *scanCopy) finish(digest string) {
	if c.file == nil {
		return
	}
	if err := c.file.Close(); err != nil || digest == "" || c.written != c.source.Size() ||
		os.Chtimes(c.file.Name(), c.source.ModTime(), c.source.ModTime()) != nil {
		c.release()
		return
	}
	s := c.owner
	s.mu.Lock()
	if s.closed || s.ready[digest] != nil {
		s.mu.Unlock()
		c.release()
		return
	}
	s.ready[digest] = c
	c.timer = time.AfterFunc(15*time.Minute, func() { s.expire(digest, c) })
	s.mu.Unlock()
	slog.Info("Ceph verification snapshot ready for fingerprinting", "bytes", c.written)
}

func (s *ScanSnapshots) expire(digest string, c *scanCopy) {
	s.mu.Lock()
	if s.ready[digest] != c {
		s.mu.Unlock()
		return
	}
	delete(s.ready, digest)
	s.backoff = min(time.Hour, max(15*time.Minute, 2*s.backoff))
	delay := s.backoff
	s.retryAt = time.Now().Add(delay)
	s.mu.Unlock()
	slog.Info("unused Ceph verification snapshot expired", "bytes", c.written, "retry_after", delay)
	c.release()
}

func (s *ScanSnapshots) Close() error {
	s.mu.Lock()
	s.closed = true
	ready := s.ready
	s.ready = nil
	s.mu.Unlock()
	for _, c := range ready {
		c.timer.Stop()
		c.release()
	}
	return nil
}

// take transfers cleanup to one job. Never trust a pathname, timestamps or
// a scanner result alone as proof: hash the private file against the exact
// catalog digest before either FFprobe or FFmpeg can use it.
func (s *ScanSnapshots) take(ctx context.Context, location storage.InspectionLocation, input, expected string) *sourceReproduction {
	if s == nil || location.Size <= 0 || location.ModifiedAt.IsZero() || expected == "" || location.ArchiveMemberPath != "" || ctx.Err() != nil {
		return nil
	}
	key := strings.ToLower(expected)
	s.mu.Lock()
	c := s.ready[key]
	if c != nil {
		delete(s.ready, key)
		c.timer.Stop()
	}
	s.mu.Unlock()
	if c == nil {
		return nil
	}
	path := c.file.Name()
	info, err := os.Lstat(input)
	if err != nil || !os.SameFile(info, c.source) || info.Size() != c.written || location.Size != c.written ||
		!info.ModTime().Equal(c.source.ModTime()) || filepath.Ext(input) != filepath.Ext(path) {
		c.release()
		return nil
	}
	local, err := os.Lstat(path)
	if err != nil || !local.Mode().IsRegular() || local.Size() != c.written || verifyMediaInputDigest(ctx, path, expected) != nil {
		c.release()
		return nil
	}
	s.mu.Lock()
	s.backoff, s.retryAt = 0, time.Time{}
	s.mu.Unlock()
	slog.Info("fingerprinting reused Ceph verification snapshot", "bytes", c.written)
	return &sourceReproduction{input: path, cleanup: c.release}
}
