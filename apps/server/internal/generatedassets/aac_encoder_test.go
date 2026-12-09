package generatedassets

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// aacEncoderRecorder records the AAC encoder a generation is given.
type aacEncoderRecorder struct{ encoder *string }

func (recorder aacEncoderRecorder) Generate(_ context.Context, _, _ string, params GenerateThumbnailParams) error {
	*recorder.encoder = params.aacEncoder
	return errors.New("recorded")
}

// TestRenditionAudioUsesTheConfiguredAACEncoder: a transcoded rendition's
// converted audio is aac by default and libfdk_aac only when Config.AACEncoder
// (the startup-resolved VELVET_AAC_ENCODER) says so, and Run hands the
// configured encoder to the generator.
func TestRenditionAudioUsesTheConfiguredAACEncoder(t *testing.T) {
	plan := transcode.Plan{Intent: transcode.IntentTranscode,
		Video:    transcode.Stream{Action: transcode.ActionCopy, SourceCodec: "h264", OutputCodec: "h264"},
		Audio:    transcode.Stream{Action: transcode.ActionTranscode, SourceCodec: "dts", OutputCodec: "aac"},
		Subtitle: transcode.Stream{Action: transcode.ActionOmit}}
	for _, test := range []struct{ configured, want string }{
		{"", "aac"}, {"aac", "aac"}, {"libfdk_aac", "libfdk_aac"},
	} {
		mediaRoot := t.TempDir()
		if err := os.WriteFile(filepath.Join(mediaRoot, "scene.mp4"), []byte("media"), 0o600); err != nil {
			t.Fatal(err)
		}
		parameters, err := json.Marshal(map[string]any{"width": 640, "height": 360, "durationMS": 60_000,
			"streamPlan": plan})
		if err != nil {
			t.Fatal(err)
		}
		repository := &generatedAssetRepositoryStub{work: storage.GeneratedAssetWork{
			Asset:      storage.GeneratedAsset{ID: "asset-transcode", Type: "transcoded_rendition", Parameters: parameters},
			Locations:  []storage.InspectionLocation{{SourceRoot: mediaRoot, RelativePath: "scene.mp4"}},
			StorageKey: "asset-transcode.mp4",
		}}
		recorded := "unset"
		service := NewWithGenerator(repository, Config{PersistentRoot: t.TempDir(), RuntimeRoot: t.TempDir(),
			TranscodeTimeout: time.Minute, AACEncoder: test.configured}, aacEncoderRecorder{encoder: &recorded})
		_, _ = service.Run(context.Background(), "asset-transcode", "job-transcode")
		if recorded != test.configured {
			t.Fatalf("Config.AACEncoder %q reached the generator as %q", test.configured, recorded)
		}

		directory := t.TempDir()
		log, ffmpeg := filepath.Join(directory, "commands.log"), filepath.Join(directory, "ffmpeg")
		if err := os.WriteFile(ffmpeg, []byte("#!/bin/sh\necho \"$*\" >> '"+log+"'\n"), 0o700); err != nil {
			t.Fatal(err)
		}
		params := GenerateThumbnailParams{AssetType: "transcoded_rendition", Width: 640, Height: 360,
			StreamPlan: plan, aacEncoder: test.configured}
		if err := (ffmpegGenerator{path: ffmpeg}).generateTranscodedRendition(context.Background(), "in.mp4",
			filepath.Join(directory, "out.mp4"), params); err != nil {
			t.Fatal(err)
		}
		commands := readCommands(t, log)
		if command := commands[len(commands)-1]; !strings.Contains(command, "-c:a "+test.want+" ") {
			t.Fatalf("Config.AACEncoder %q: rendition command %q, want -c:a %s", test.configured, command, test.want)
		}
	}
}
