package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"hash/crc32"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/synctest"
	"time"
)

func TestDurableResumeIndex(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "source")
	if err := os.WriteFile(path, make([]byte, 2048), 0600); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	digest := strings.Repeat("ab", 32)
	e := &resumeIndex{info: info, digest: digest, moovStart: 1536, moovLen: 512, times: []int64{0, 2000}, offsets: []int64{64, 1024}}
	cache := &resumeIndexCache{root: dir}
	cache.persist(t.Context(), e)
	file := cache.diskPath(digest)
	data, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	load := func(info os.FileInfo, digest string) string {
		other := &resumeIndexCache{root: dir}
		got, kind, _ := other.load(t.Context(), bytes.NewReader(nil), info, digest, 1<<20)
		if kind == "disk" && (got.offset(2500) != 1024 || got.moovStart != 1536 || got.moovLen != 512) {
			t.Fatal("wrong restored data")
		}
		return kind
	}
	if load(info, digest) != "disk" || load(info, strings.Repeat("ac", 32)) == "disk" || cache.diskPath("../outside") != "" {
		t.Fatal("identity")
	}
	if err := os.Chtimes(path, time.Now(), info.ModTime().Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	newer, _ := os.Stat(path)
	if load(newer, digest) == "disk" {
		t.Fatal("stale mtime")
	}
	write := func(data []byte) {
		if err := os.WriteFile(file, data, 0600); err != nil {
			t.Fatal(err)
		}
		if load(info, digest) == "disk" {
			t.Fatal("invalid hint accepted")
		}
	}
	write(data[:len(data)-1])
	data[resumeHeader+8] ^= 1
	write(data)
	binary.LittleEndian.PutUint64(data[resumeHeader+8:], uint64(info.Size()))
	binary.LittleEndian.PutUint32(data[len(data)-4:], crc32.ChecksumIEEE(data[:len(data)-4]))
	write(data)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cache.persist(ctx, e)
	if load(info, digest) == "disk" {
		t.Fatal("cancelled write")
	}
}

func TestBoundedIndexEviction(t *testing.T) {
	dir := t.TempDir()
	create := func(id string, ago time.Duration) string {
		path := filepath.Join(dir, strings.Repeat(id, 64)+".idx")
		if err := os.WriteFile(path, []byte("a"), 0600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, time.Now(), time.Now().Add(-ago)); err != nil {
			t.Fatal(err)
		}
		return path
	}
	oldest := create("a", time.Hour)
	fresh := create("b", 0)
	unrelated := create("x", time.Hour*2)
	if !reserveIndexSpace(dir, 1, 8192) {
		t.Fatal("eviction failed")
	}
	if _, err := os.Stat(oldest); !os.IsNotExist(err) {
		t.Fatal("oldest retained")
	}
	for _, keep := range []string{fresh, unrelated} {
		if _, err := os.Stat(keep); err != nil {
			t.Fatal(err)
		}
	}
}

func TestIndexJoinIsNotAHit(t *testing.T) {
	path := t.TempDir()
	info, _ := os.Stat(path)
	synctest.Test(t, func(t *testing.T) {
		e := &resumeIndex{info: info, ready: make(chan struct{}), times: []int64{0}}
		cache := &resumeIndexCache{entries: []*resumeIndex{e}}
		var kind string
		var elapsed time.Duration
		go func() { _, kind, elapsed = cache.load(t.Context(), nil, info, "", 1<<20) }()
		synctest.Wait()
		time.Sleep(250 * time.Millisecond)
		close(e.ready)
		synctest.Wait()
		if kind != "joined" || elapsed != 250*time.Millisecond {
			t.Fatalf("%s %v", kind, elapsed)
		}
		if _, kind, elapsed = cache.load(t.Context(), nil, info, "", 1<<20); kind != "hit" || elapsed != 0 {
			t.Fatalf("%s %v", kind, elapsed)
		}
	})
}

func TestReadAheadUsesFirstMediaAndGrid(t *testing.T) {
	idx := &resumeIndex{times: []int64{0, 1000, 2000}, offsets: []int64{8 << 20, 13 << 20, 17 << 20}}
	for _, tc := range []struct{ step, end int64 }{{1000, 13 << 20}, {2000, 17 << 20}} {
		start, length := idx.openingRange(32<<20, 0, idx.offsets[0], tc.step)
		if start != 8<<20-256<<10 || start+length != tc.end {
			t.Fatalf("%d + %d", start, length)
		}
	}
}
