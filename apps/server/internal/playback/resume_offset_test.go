package playback

import (
	"bytes"
	"context"
	"encoding/binary"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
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
	moov, _ := findMoov(f, 8<<20, 16)
	for _, ms := range []int64{1, 2999, 3000, 12300, 19000} {
		if got, want := mp4ResumeOffset(context.Background(), moov, ms), positions[ms/3000]; got != want {
			t.Fatalf("at %d ms got offset %d want %d", ms, got, want)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if mp4ResumeOffset(ctx, moov, 12000) != 0 || mp4ResumeOffset(context.Background(), moov, 0) != 0 || mp4ResumeOffset(context.Background(), []byte("invalid"), 12000) != 0 {
		t.Fatal("unexpected prefetch")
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
	for i, want := range []int64{100, 111, 200, 213, 300} {
		if got := mp4SampleOffset(table, uint32(i+1)); got != 1<<32+want {
			t.Fatalf("sample %d offset %d", i+1, got)
		}
	}
	fixed := bytes.Join([][]byte{runs, box("stco", 3, 100, 200, 300), box("stsz", 20, 5)}, nil)
	if mp4SampleOffset(fixed, 4) != 220 || mp4SampleOffset(fixed, 6) != 0 {
		t.Fatal("unexpected constant-size sample offset")
	}
	for i := range table {
		if mp4SampleOffset(table[:i], 3) != 0 {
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
	if got, hit := cache.read(t.Context(), bytes.NewReader(nil), info); hit || got != nil {
		t.Fatal("cached failed read")
	}
	if got, hit := cache.read(t.Context(), file, info); hit || string(got) != "first" {
		t.Fatal("cold read")
	}
	if got, hit := cache.read(t.Context(), bytes.NewReader(nil), info); !hit || string(got) != "first" {
		t.Fatal("did not reuse warmed index")
	}
	if got, hit := cache.read(t.Context(), file, write("changed")); hit || string(got) != "changed" {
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
	var cache resumeIndexCache
	results := make(chan bool, 8)
	for range 8 {
		go func() {
			data, reused := cache.read(t.Context(), file, info)
			if string(data) != "index" {
				t.Errorf("wrong index %q", data)
			}
			results <- reused
		}()
	}
	reads := 0
	for range 8 {
		if !<-results {
			reads++
		}
	}
	if reads != 1 {
		t.Fatalf("got %d reads, want one", reads)
	}
}
