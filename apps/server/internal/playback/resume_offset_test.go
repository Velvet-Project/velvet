package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
)

func TestMP4ResumeOffsetMatchesFFprobe(t *testing.T) {
	fixture := longGOPFixture(t)
	path := filepath.Join(fixture.source, "long-gop.mp4")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	output, err := exec.Command(fixture.ffprobe, "-v", "error", "-select_streams", "v:0", "-show_packets", "-show_entries", "packet=pos,flags", "-of", "csv=p=0", path).Output()
	if err != nil {
		t.Fatal(err)
	}
	var positions []int64
	for _, line := range strings.Split(string(output), "\n") {
		pos, flags, _ := strings.Cut(line, ",")
		if strings.HasPrefix(flags, "K") {
			offset, err := strconv.ParseInt(pos, 10, 64)
			if err != nil {
				t.Fatal(err)
			}
			positions = append(positions, offset)
		}
	}
	if len(positions) != 7 {
		t.Fatalf("got %d keyframes", len(positions))
	}
	info, err := f.Stat()
	if err != nil {
		t.Fatal(err)
	}
	var cache resumeIndexCache
	index, hit := cache.read(t.Context(), f, info)
	if hit || !slices.Equal(index.offsets, positions) {
		t.Fatalf("wrong keyframe offsets: %v", index.offsets)
	}
	if got, reused := cache.read(t.Context(), bytes.NewReader(nil), info); !reused || got != index {
		t.Fatal("missed index")
	}
	for _, ms := range []int64{1, 2999, 3000, 12300, 19000} {
		if got, want := index.offset(ms), positions[ms/3000]; got != want {
			t.Fatalf("at %d ms got offset %d want %d", ms, got, want)
		}
	}
	if index.offset(0) != 0 {
		t.Fatal("unexpected prefetch")
	}
}

func TestResumeIndexLargeTail(t *testing.T) {
	fixture := longGOPFixture(t)
	path := filepath.Join(fixture.source, "long-gop.mp4")
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	var cache resumeIndexCache
	original, _ := cache.read(t.Context(), bytes.NewReader(data), info)
	if !original.valid() || original.moovStart+original.moovLen != info.Size() {
		t.Fatal("fixture needs an indexed trailing moov")
	}
	// Pad the final box without moving any media. Keyframes must still
	// seek to the same bytes after the larger index is read.
	const size = 9_611_300
	off := original.moovStart
	data = append(data, mp4TestBox("free", make([]byte, size-original.moovLen-8))...)
	binary.BigEndian.PutUint32(data[off:], size)
	if err := os.WriteFile(path, data, 0600); err != nil {
		t.Fatal(err)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	got, hit := cache.read(t.Context(), bytes.NewReader(data), info)
	if hit || !got.valid() || got.moovLen != size || !slices.Equal(got.offsets, original.offsets) || !slices.Equal(got.times, original.times) {
		t.Fatal("lost keyframes with a large tail index")
	}
	// A declared payload over the limit must be rejected before a read.
	binary.BigEndian.PutUint32(data[off:], resumeMoovMax+9)
	var over resumeIndexCache
	rejected, _ := over.read(t.Context(), bytes.NewReader(data), info)
	if rejected.moovLen != 0 || rejected.aborted || rejected.valid() {
		t.Fatal("attempted to read an oversized index")
	}
}

func TestMP4SampleOffset(t *testing.T) {
	box := func(kind string, values ...uint32) []byte {
		data := make([]byte, 4)
		for _, v := range values {
			data = binary.BigEndian.AppendUint32(data, v)
		}
		return mp4TestBox(kind, data)
	}
	runs := box("stsc", 2, 1, 2, 1, 3, 1, 1)
	offsets := box("co64", 3, 1, 100, 1, 200, 1, 300)
	table := bytes.Join([][]byte{runs, offsets, box("stsz", 0, 5, 11, 12, 13, 14, 15)}, nil)
	got := mp4SampleOffsets(t.Context(), table, []uint32{1, 2, 3, 4, 5})
	if !slices.Equal(got, []int64{1<<32 + 100, 1<<32 + 111, 1<<32 + 200, 1<<32 + 213, 1<<32 + 300}) {
		t.Fatalf("wrong offsets %v", got)
	}
	fixed := bytes.Join([][]byte{runs, box("stco", 3, 100, 200, 300), box("stsz", 20, 5)}, nil)
	if !slices.Equal(mp4SampleOffsets(t.Context(), fixed, []uint32{2, 4, 5}), []int64{120, 220, 300}) || mp4SampleOffsets(t.Context(), fixed, []uint32{6}) != nil {
		t.Fatal("unexpected constant-size sample offset")
	}
	for i := range table {
		if mp4SampleOffsets(t.Context(), table[:i], []uint32{3}) != nil {
			t.Fatal("truncated table accepted")
		}
	}
}

func TestPlaybackReadRange(t *testing.T) {
	for _, tc := range []struct{ size, offset, start, length int64 }{
		{0, 0, 0, 0}, {100, 0, 0, 100}, {10 << 20, 0, 0, 2 << 20},
		{10 << 20, 10 << 20, 0, 2 << 20}, {10 << 20, -1, 0, 2 << 20},
		{10 << 20, 128 << 10, 0, 4 << 20}, {10 << 20, 5 << 20, (5 << 20) - (256 << 10), 4 << 20},
		{10 << 20, (10 << 20) - 1, (10 << 20) - 1 - (256 << 10), (256 << 10) + 1},
	} {
		if start, length := playbackReadRange(tc.size, tc.offset); start != tc.start || length != tc.length {
			t.Errorf("size %d offset %d: got %d+%d", tc.size, tc.offset, start, length)
		}
	}
}

func TestResumeIndexCache(t *testing.T) {
	var cache resumeIndexCache
	path := filepath.Join(t.TempDir(), "test.mp4")
	write := func(data string) os.FileInfo {
		t.Helper()
		if err := os.WriteFile(path, mp4TestBox("moov", []byte(data)), 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		return info
	}
	info := write("first")
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	cache.read(ctx, file, info)
	if cache.contains(info) {
		t.Fatal("cached cancelled read")
	}
	cache.read(t.Context(), bytes.NewReader(nil), info)
	if cache.contains(info) {
		t.Fatal("cached failed read")
	}
	first, _ := cache.read(t.Context(), file, info)
	if !cache.contains(info) || first.offset(42) != 0 {
		t.Fatal("unsupported table should have a negative cache entry")
	}
	if got, hit := cache.read(t.Context(), bytes.NewReader(nil), info); hit || got != first {
		t.Fatal("negative lookup retried or logged as successful")
	}
	if changed, _ := cache.read(t.Context(), file, write("changed")); changed == first {
		t.Fatal("stale index")
	}
}

func TestResumeIndexSharesInFlightRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "source")
	if err := os.WriteFile(path, mp4TestBox("moov", []byte("index")), 0600); err != nil {
		t.Fatal(err)
	}
	file, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	synctest.Test(t, func(t *testing.T) {
		leader := &resumeIndex{info: info, ready: make(chan struct{})}
		cache := resumeIndexCache{entries: []*resumeIndex{leader}}
		var result *resumeIndex
		go func() { result, _ = cache.read(t.Context(), file, info) }()
		synctest.Wait()
		cache.entries = nil
		leader.aborted = true
		close(leader.ready)
		synctest.Wait()
		if result == nil || result == leader || !cache.contains(info) {
			t.Fatal("live waiter failed to retry aborted index read")
		}
	})
	var cache resumeIndexCache
	results := make(chan *resumeIndex, 8)
	for range 8 {
		go func() {
			data, _ := cache.read(t.Context(), file, info)
			results <- data
		}()
	}
	first := <-results
	for range 7 {
		if <-results != first {
			t.Fatal("multiple indexes for same file")
		}
	}
}

func TestResumeIndexLRU(t *testing.T) {
	var cache resumeIndexCache
	dir := t.TempDir()
	var infos []os.FileInfo
	for n := range resumeIndexLimit + 1 {
		path := filepath.Join(dir, strconv.Itoa(n))
		data := []byte("not-an-mp4")
		if err := os.WriteFile(path, data, 0600); err != nil {
			t.Fatal(err)
		}
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		infos = append(infos, info)
		if n == resumeIndexLimit && !cache.contains(infos[0]) {
			t.Fatal("evicted too early")
		}
		cache.read(t.Context(), bytes.NewReader(data), info)
	}
	if !cache.contains(infos[0]) || cache.contains(infos[1]) || len(cache.entries) != resumeIndexLimit {
		t.Fatal("wrong eviction")
	}
}

func TestOpeningRangeCoversSeekAndFirstSecond(t *testing.T) {
	idx := &resumeIndex{times: []int64{0, 2000, 4000, 6000}, offsets: []int64{100, 2 << 20, 9 << 20, 30 << 20}}
	for _, tc := range []struct{ ms, want int64 }{{2100, 7<<20 + 256<<10}, {3900, 12 << 20}, {7000, 10<<20 + 256<<10}} {
		_, length := idx.openingRange(40<<20, tc.ms, idx.offset(tc.ms), 1000)
		if length != tc.want {
			t.Fatalf("at %d: got %d want %d", tc.ms, length, tc.want)
		}
	}
}

func TestResumeIndexRange(t *testing.T) {
	data := bytes.Repeat([]byte("index-offset"), 750000)
	for _, size := range []int{8, 512 << 10, 512<<10 + 1, 2<<20 + 13, 8 << 20} {
		buf := make([]byte, size)
		n, err := readIndexRange(t.Context(), bytes.NewReader(data), buf, 19)
		if err != nil || n != size || !bytes.Equal(buf, data[19:19+size]) {
			t.Fatalf("size %d got %d: %v", size, n, err)
		}
	}
	buf := make([]byte, 3<<20)
	n, err := readIndexRange(t.Context(), bytes.NewReader(data[:1100000]), buf, 7)
	if err == nil || n != 1099993 {
		t.Fatalf("short read %d: %v", n, err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	if n, err := readIndexRange(ctx, bytes.NewReader(data), buf, 0); n != 0 || err != context.Canceled {
		t.Fatalf("cancelled read %d: %v", n, err)
	}
}

func (c *resumeIndexCache) contains(info os.FileInfo) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lookupLocked(info, "") != nil
}

func (c *resumeIndexCache) read(ctx context.Context, file io.ReaderAt, info os.FileInfo) (*resumeIndex, bool) {
	e, kind, _ := c.load(ctx, file, info, "", 1<<20)
	return e, kind == "hit" || kind == "joined"
}
