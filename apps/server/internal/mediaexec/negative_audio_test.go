package mediaexec

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func fakeFFmpeg(t *testing.T, help string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ffmpeg")
	if err := os.WriteFile(path, []byte("#!/bin/sh\ncat <<'HELP'\n"+help+"\nHELP\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestSupportsNegativeAudioDropReadsTheNoiseFilter(t *testing.T) {
	withDrop := fakeFFmpeg(t, "Bit stream filter noise\nnoise AVOptions:\n  -amount            <string>     ...VA...B..\n  -drop              <string>     ...VA...B..")
	withoutDrop := fakeFFmpeg(t, "Bit stream filter noise\nnoise AVOptions:\n  -amount            <int>        ...VA...B..\n  -dropamount        <int>        ...VA...B..")
	if !SupportsNegativeAudioDrop(context.Background(), withDrop) {
		t.Fatal("an FFmpeg with the drop expression was refused")
	}
	if SupportsNegativeAudioDrop(context.Background(), withoutDrop) {
		t.Fatal("an FFmpeg with only dropamount was taken")
	}
	if SupportsNegativeAudioDrop(context.Background(), filepath.Join(t.TempDir(), "missing")) {
		t.Fatal("a missing FFmpeg was taken")
	}
}

func TestWithoutNegativeAudioDropKeepsEverythingElse(t *testing.T) {
	arguments := append([]string{"-c:a", "aac"}, NegativeAudioDropArgs...)
	arguments = append(arguments, "-f", "hls")
	if !HasNegativeAudioDrop(arguments) {
		t.Fatal("not found")
	}
	if got := WithoutNegativeAudioDrop(arguments); !slices.Equal(got, []string{"-c:a", "aac", "-f", "hls"}) || HasNegativeAudioDrop(got) {
		t.Fatalf("got %q", got)
	}
}

func TestSupportsNegativeAudioDropKeepsNoAnswerFromAStoppedProbe(t *testing.T) {
	path := fakeFFmpeg(t, "noise AVOptions:\n  -drop              <string>")
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if SupportsNegativeAudioDrop(ctx, path) {
		t.Fatal("a stopped probe answered yes")
	}
	// The next build asks again and gets the real answer.
	if !SupportsNegativeAudioDrop(context.Background(), path) {
		t.Fatal("a stopped probe's no was kept")
	}
}
