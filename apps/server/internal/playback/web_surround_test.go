package playback

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// TestWebSurroundAudioStaysCopied: a browser that lists AC-3 and E-AC-3 (as
// Web does where it plays them) gets them copied, with direct play or a remux
// and a VOD server; one that does not gets AAC.
func TestWebSurroundAudioStaysCopied(t *testing.T) {
	t.Parallel()
	web := func(audio ...string) ClientCapabilities {
		return ClientCapabilities{Containers: []string{"mp4", "mov", "hls", "fmp4"}, VideoCodecs: []string{"h264"},
			AudioCodecs: audio, SubtitleFormats: []string{"webvtt"}, Projections: []string{"rectilinear"},
			StereoLayouts: []string{"mono"}, MaxWidth: 4096, MaxHeight: 2160, MaxBitrate: 200_000_000, MaxH264Level: 52,
			AllowRemux: true, AllowTranscode: true}
	}
	for _, tc := range []struct {
		name, codec, container string
		client                 ClientCapabilities
		intent                 Intent
		audio                  transcode.Action
	}{
		{"E-AC-3 MP4 plays directly", "eac3", "mov,mp4,m4a,3gp,3g2,mj2", web("aac", "ac3", "eac3"), IntentDirect, transcode.ActionCopy},
		{"AC-3 Matroska remuxes with its audio copied", "ac3", "matroska,webm", web("aac", "ac3", "eac3"), IntentRemux, transcode.ActionCopy},
		{"E-AC-3 converts where the browser lacks it", "eac3", "mov,mp4,m4a,3gp,3g2,mj2", web("aac", "opus"), IntentTranscode, transcode.ActionTranscode},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			graph := startOffsetGraph("h264", 600_000)
			rendition := &graph.Editions[0].Presentations[0].Renditions[0].Rendition
			rendition.Container, rendition.AudioCodec = tc.container, tc.codec
			catalog := audioCatalog{countingCatalog: &countingCatalog{graph: graph},
				audio: []storage.AudioStream{{Codec: tc.codec, Channels: 6, ChannelLayout: "5.1(side)"}}, known: true}
			service := New(catalog, playbackCapabilitySourceStub{})
			service.SetDelivery(&deliveryStarterStub{})
			service.SetVOD(true)
			plan, err := service.Resolve(context.Background(), "scene-1", Request{Capabilities: tc.client})
			if err != nil {
				t.Fatal(err)
			}
			if plan.Intent != tc.intent || plan.Streams.Audio.Action != tc.audio {
				t.Fatalf("plan = %s with audio %s (%v), want %s with %s", plan.Intent, plan.Streams.Audio.Action,
					plan.ReasonCodes, tc.intent, tc.audio)
			}
			if tc.intent == IntentDirect {
				return
			}
			var stored transcode.Plan
			if err := json.Unmarshal([]byte(catalog.created.StreamPlanJSON), &stored); err != nil {
				t.Fatal(err)
			}
			if stored.Audio.Action != tc.audio {
				t.Fatalf("stored audio %s, want %s", stored.Audio.Action, tc.audio)
			}
		})
	}
}
