package generatedassets

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

// recordingFFmpeg is an FFmpeg stand-in that writes its $0, every argument
// and its whole environment to a file, NUL-separated, and returns the
// file's path.
func recordingFFmpeg(t *testing.T) (string, string) {
	t.Helper()
	directory := t.TempDir()
	record := filepath.Join(directory, "record")
	script := "#!/bin/sh\n{ printf '%s\\0' \"$0\" \"$@\"; printf '%s\\0' ---; env -0 2>/dev/null || env; } > " +
		record + "\nexit 1\n"
	path := filepath.Join(directory, "ffmpeg")
	if err := os.WriteFile(path, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return path, record
}

// TestLowPriorityGrabKeepsFFmpegArgumentsAndEnvironment runs the same grab
// at normal and at the lowest priority: through nice, FFmpeg must see the
// same path, the byte-identical arguments of the Stash-equivalent grab and
// the same environment.
func TestLowPriorityGrabKeepsFFmpegArgumentsAndEnvironment(t *testing.T) {
	if niceTool() == "" {
		t.Skip("this host has no nice(1); TestGrabWithoutNiceRunsAtNormalPriority covers it")
	}
	ffmpeg, record := recordingFFmpeg(t)
	arguments := stashPHashFrameArgs(ffmpegGenerator{path: ffmpeg}, "scene with spaces.mp4", 12.345, true, 0)
	recorded := map[bool][]byte{}
	for _, normal := range []bool{true, false} {
		generator := ffmpegGenerator{path: ffmpeg, normalPriority: normal}
		command := generator.frameGrabCommand(context.Background(), arguments)
		// The grab keeps its arguments, with the protocol whitelist before the input.
		wantArgs := append([]string{ffmpeg}, mediaexec.FFmpegArgs(arguments)...)
		if !normal {
			// nice (and ionice, where present) exec ffmpeg with these
			// arguments after their own.
			wrapper := []string{command.Path, "-n", strconv.Itoa(lowestNice)}
			if ionice := ioniceTool(); ionice != "" {
				wrapper = append(wrapper, ionice, "-c", "3", "-t")
			}
			wantArgs = append(wrapper, wantArgs...)
			if command.Path != niceTool() {
				t.Fatalf("low-priority grab runs %s, want %s", command.Path, niceTool())
			}
		}
		if !slices.Equal(command.Args, wantArgs) || command.Env != nil {
			t.Fatalf("normal %t: command %q (env %q), want %q with the inherited environment", normal,
				command.Args, command.Env, wantArgs)
		}
		if _, err := generator.grabStashPHashFrame(context.Background(), "scene with spaces.mp4", 12.345, true, 0); err == nil {
			t.Fatal("the stand-in's grab succeeded")
		}
		payload, err := os.ReadFile(record)
		if err != nil {
			t.Fatal(err)
		}
		recorded[normal] = payload
	}
	if !bytes.Equal(recorded[true], recorded[false]) {
		t.Fatalf("FFmpeg saw different arguments or environment through nice:\n%q\n%q", recorded[true], recorded[false])
	}
	if !bytes.Contains(recorded[false], []byte("\x00-ss\x0012.345\x00")) {
		t.Fatalf("record %q lacks the grab's arguments", recorded[false])
	}
}

// TestGrabWithoutNiceRunsAtNormalPriority takes nice away: a software grab
// then runs FFmpeg directly, at normal priority, with the same arguments.
func TestGrabWithoutNiceRunsAtNormalPriority(t *testing.T) {
	previous := niceTool
	niceTool = func() string { return "" }
	t.Cleanup(func() { niceTool = previous })
	arguments := []string{"-v", "error", "-i", "scene.mp4"}
	command := (ffmpegGenerator{path: "/opt/ffmpeg"}).frameGrabCommand(context.Background(), arguments)
	if command.Path != "/opt/ffmpeg" || !slices.Equal(command.Args, append([]string{"/opt/ffmpeg"}, mediaexec.FFmpegArgs(arguments)...)) {
		t.Fatalf("without nice: %s %q, want FFmpeg run directly", command.Path, command.Args)
	}
	// A hardware grab never goes through nice, with or without it.
	niceTool = previous
	hardware := (ffmpegGenerator{path: "/opt/ffmpeg", hwaccel: "vaapi"}).frameGrabCommand(context.Background(), arguments)
	if hardware.Path != "/opt/ffmpeg" {
		t.Fatalf("hardware grab runs %s, want FFmpeg directly", hardware.Path)
	}
}

func TestAssetPriorityFollowsBackgroundJobNotThreadLimit(t *testing.T) {
	oldNice, oldIO := niceTool, ioniceTool
	t.Cleanup(func() { niceTool, ioniceTool = oldNice, oldIO })
	niceTool = func() string { return "/usr/bin/nice" }
	ioniceTool = func() string { return "/usr/bin/ionice" }
	const tool = "/opt/ffmpeg"
	args := []string{"-i", "input with spaces.mp4", "-vf", "scale=320:-2", "out.mp4"}
	for _, tc := range []struct {
		name   string
		ctx    context.Context
		prefix []string
	}{
		{"interactive", t.Context(), nil},
		{"probe", mediaexec.WithThreadLimit(t.Context(), 2), nil},
		{"backlog", withCPUAllotment(WithBackgroundMedia(t.Context()), 2, false), []string{"/usr/bin/nice", "-n", "19", "/usr/bin/ionice", "-c", "3", "-t"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cmd := assetFFmpeg(tc.ctx, tool, args...)
			want := append(tc.prefix, tool)
			want = append(want, mediaexec.FFmpegArgs(args, mediaexec.ThreadLimit(tc.ctx))...)
			if !slices.Equal(cmd.Args, want) {
				t.Fatalf("got %q, want %q", cmd.Args, want)
			}
		})
	}
	ctx := WithBackgroundMedia(t.Context())
	if cmd := (ffmpegGenerator{path: tool, normalPriority: true}).frameGrabCommand(ctx, args); cmd.Path != tool {
		t.Fatalf("fingerprint override ignored: %s", cmd.Path)
	}
	niceTool = func() string { return "" }
	if cmd := assetFFmpeg(ctx, tool, args...); cmd.Path != tool {
		t.Fatalf("no nice: %s", cmd.Path)
	}
}
