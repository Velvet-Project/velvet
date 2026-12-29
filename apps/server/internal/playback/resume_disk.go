package playback

import (
	"context"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"hash/crc32"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
)

// Only seek hints go on disk. Never use these offsets as an authorization,
// a copy grid, or a substitute for FFmpeg's own source validation.
// 32 independent 8 MiB buckets bound eviction work and total data to 256 MiB.
const (
	resumeBucketBytes = 8 << 20
	resumeHeader      = 32 + 4*8 // catalog SHA, source size, mtime, moov start and size
	resumeDiskMax     = resumeHeader + keyframeIndexMax*16 + 4
)

func (c *resumeIndexCache) diskPath(digest string) string {
	if c.root == "" || len(digest) != 64 {
		return ""
	}
	id, err := hex.DecodeString(digest)
	if err != nil {
		return ""
	}
	// Derive a cache-only name. No locator or raw blob ID enters the path.
	key := sha256.Sum256(append([]byte("velvet-resume-v1:"), id...))
	name := hex.EncodeToString(key[:])
	return filepath.Join(c.root, hex.EncodeToString([]byte{key[0] % 32}), name+".idx")
}

func (e *resumeIndex) valid() bool {
	size := e.info.Size()
	if e.moovStart < 0 || e.moovLen <= 0 || e.moovLen > resumeMoovMax+16 || e.moovStart > size-e.moovLen ||
		len(e.times) == 0 || len(e.times) != len(e.offsets) || len(e.times) > keyframeIndexMax {
		return false
	}
	for i, t := range e.times {
		if t < 0 || e.offsets[i] <= 0 || e.offsets[i] >= size || (i > 0 && (t < e.times[i-1] || e.offsets[i] <= e.offsets[i-1])) {
			return false
		}
	}
	return true
}

func (c *resumeIndexCache) restore(e *resumeIndex) bool {
	path := c.diskPath(e.digest)
	if path == "" {
		return false
	}
	st, err := os.Lstat(path)
	if err != nil || !st.Mode().IsRegular() || st.Size() > resumeDiskMax || st.Size() < resumeHeader+20 {
		return false
	}
	f, err := os.Open(path)
	if err != nil {
		return false
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, resumeDiskMax+1))
	if err != nil || int64(len(data)) != st.Size() {
		return false
	}
	b := data[:len(data)-4]
	if (len(b)-resumeHeader)%16 != 0 || crc32.ChecksumIEEE(b) != binary.LittleEndian.Uint32(data[len(b):]) ||
		!strings.EqualFold(hex.EncodeToString(b[:32]), e.digest) {
		return false
	}
	b = b[32:]
	next := func() int64 { n := int64(binary.LittleEndian.Uint64(b)); b = b[8:]; return n }
	if next() != e.info.Size() || next() != e.info.ModTime().UnixNano() {
		return false
	}
	candidate := resumeIndex{info: e.info, moovStart: next(), moovLen: next()}
	candidate.times = make([]int64, len(b)/16)
	candidate.offsets = make([]int64, len(candidate.times))
	for i := range candidate.times {
		candidate.times[i], candidate.offsets[i] = next(), next()
	}
	if !candidate.valid() {
		return false
	}
	e.times, e.offsets = candidate.times, candidate.offsets
	e.moovStart, e.moovLen = candidate.moovStart, candidate.moovLen
	if time.Since(st.ModTime()) > time.Hour {
		now := time.Now()
		_ = os.Chtimes(path, now, now)
	}
	return true
}

func (c *resumeIndexCache) persist(ctx context.Context, e *resumeIndex) {
	path := c.diskPath(e.digest)
	if path == "" || !e.valid() || ctx.Err() != nil {
		return
	}
	b, _ := hex.DecodeString(e.digest)
	add := func(v int64) { b = binary.LittleEndian.AppendUint64(b, uint64(v)) }
	add(e.info.Size())
	add(e.info.ModTime().UnixNano())
	add(e.moovStart)
	add(e.moovLen)
	for i, t := range e.times {
		add(t)
		add(e.offsets[i])
	}
	b = binary.LittleEndian.AppendUint32(b, crc32.ChecksumIEEE(b))
	c.diskMu.Lock()
	defer c.diskMu.Unlock()
	dir := filepath.Dir(path)
	if ctx.Err() != nil || os.MkdirAll(dir, 0700) != nil || generatedassets.CheckMediaSpace(dir) != nil ||
		!reserveIndexSpace(dir, int64(len(b)), resumeBucketBytes) {
		return
	}
	f, err := os.CreateTemp(dir, ".seek-")
	if err != nil {
		return
	}
	defer os.Remove(f.Name())
	_, err = f.Write(b)
	if f.Close() != nil || err != nil || ctx.Err() != nil {
		return
	}
	_ = os.Rename(f.Name(), path)
}

func indexCharge(size int64) int64 { return max(4096, (size+4095)&^4095) }

func reserveIndexSpace(dir string, size, limit int64) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	var files []os.FileInfo
	used := indexCharge(size)
	for _, entry := range entries {
		name := entry.Name()
		if !entry.Type().IsRegular() {
			continue
		}
		if strings.HasPrefix(name, ".seek-") {
			_ = os.Remove(filepath.Join(dir, name))
			continue
		}
		if len(name) != 68 || !strings.HasSuffix(name, ".idx") {
			continue
		}
		if _, err := hex.DecodeString(name[:64]); err != nil {
			continue
		}
		st, err := entry.Info()
		if err != nil {
			return false
		}
		files = append(files, st)
		used += indexCharge(st.Size())
	}
	if used <= limit {
		return true
	}
	sort.Slice(files, func(i, j int) bool { return files[i].ModTime().Before(files[j].ModTime()) })
	for _, st := range files {
		if os.Remove(filepath.Join(dir, st.Name())) != nil {
			return false
		}
		used -= indexCharge(st.Size())
		if used <= limit {
			return true
		}
	}
	return false
}
