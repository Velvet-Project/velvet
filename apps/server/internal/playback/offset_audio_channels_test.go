package playback

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// testFFmpeg is the FFmpeg under test (VELVET_TEST_FFMPEG runs another build,
// such as the shipped 8.1.2) and the one that makes sources and measures the
// output (VELVET_TEST_FIXTURE_FFMPEG, for a minimal build under test).
func testFFmpeg(t *testing.T) (underTest, measuring string) {
	t.Helper()
	underTest = os.Getenv("VELVET_TEST_FFMPEG")
	if underTest == "" {
		var err error
		if underTest, err = exec.LookPath("ffmpeg"); err != nil {
			t.Skip("ffmpeg unavailable")
		}
	}
	measuring = os.Getenv("VELVET_TEST_FIXTURE_FFMPEG")
	if measuring == "" {
		measuring = underTest
	}
	return underTest, measuring
}

// offsetAudioPlan is the audio part of an offset session's plan for a stream.
func offsetAudioPlan(t *testing.T, layout string, channels int) (transcode.Plan, offsetAudioPolicy) {
	t.Helper()
	inspected := layout
	if strings.HasSuffix(layout, "c") {
		inspected = "" // an unspecified layout
	}
	policy, ok := offsetAudio(storage.AudioStream{Channels: int64(channels), ChannelLayout: inspected}, 0)
	if !ok {
		t.Fatalf("layout %s has no offset policy", layout)
	}
	return transcode.Plan{Audio: transcode.Stream{Action: transcode.ActionTranscode, OutputCodec: "aac"},
		ExpectedAudioBitrate: policy.Bitrate, ExpectedAudioChannels: policy.Channels,
		AudioChannelLayout: policy.Layout, AudioSourceLayout: policy.SourceLayout}, policy
}

// TestOffsetAudioArgumentsMatchForEitherAACEncoder: an operator who opts in
// to libfdk_aac gets the same bitrate and layout chain (aformat, or the
// verified height fold) as aac; only the -c:a value differs, and anything
// but libfdk_aac is aac.
func TestOffsetAudioArgumentsMatchForEitherAACEncoder(t *testing.T) {
	t.Parallel()
	for _, test := range []struct {
		layout   string
		channels int
	}{{"stereo", 2}, {"5.1", 6}, {"7.1", 8}, {"8c", 8}, {"5.1.2", 8}, {"7.1.4", 12}} {
		plan, _ := offsetAudioPlan(t, test.layout, test.channels)
		native := audioTranscodeArguments(plan, "aac")
		fdk := audioTranscodeArguments(plan, "libfdk_aac")
		if len(native) < 4 || native[1] != "aac" || fdk[1] != "libfdk_aac" ||
			strings.Join(native[2:], " ") != strings.Join(fdk[2:], " ") || native[2] != "-b:a" {
			t.Fatalf("%s: aac %q and libfdk_aac %q differ beyond the encoder", test.layout, native, fdk)
		}
		if unknown := audioTranscodeArguments(plan, "aac_at"); strings.Join(unknown, " ") != strings.Join(native, " ") {
			t.Fatalf("%s: unknown encoder gives %q, want the aac arguments", test.layout, unknown)
		}
	}
}

// heightGainDB is the level of a height folded into its bed channel.
var heightGainDB = 20 * math.Log10(0.7071)

// TestOffsetAudioCarriesEveryChannel checks the offset
// AAC conversion with the real FFmpeg, one source channel at a time: a tone on
// that channel only must come out in the output channel it belongs to, at its
// level (bed channels at unity, a height at -3 dB, within 0.5 dB), and
// nowhere else. Heights fold into the bed channel below them (front heights
// into FL/FR, rear heights into the back pair), which FFmpeg's default 7.1
// matrix does not do for rear heights.
//
// The expected mapping and levels are written out here by channel name,
// independently of the production matrices.
func TestOffsetAudioCarriesEveryChannel(t *testing.T) {
	ffmpeg, measuring := testFFmpeg(t)
	heights := map[string]bool{"TFL": true, "TFR": true, "TBL": true, "TBR": true}
	for _, test := range []struct {
		layout   string // source layout; "6c"/"8c" for an unspecified one
		channels []string
		output   []string
		mapping  map[string]string // source channel -> output channel, when renamed
	}{
		{layout: "mono", channels: []string{"FC"}, output: []string{"FC"}},
		{layout: "stereo", channels: []string{"FL", "FR"}, output: []string{"FL", "FR"}},
		{layout: "quad", channels: []string{"FL", "FR", "BL", "BR"}, output: []string{"FL", "FR", "BL", "BR"}},
		{layout: "5.1", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR"}},
		{layout: "5.1(side)", channels: []string{"FL", "FR", "FC", "LFE", "SL", "SR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR"}, mapping: map[string]string{"SL": "BL", "SR": "BR"}},
		{layout: "6c", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR"}},
		{layout: "6.1", channels: []string{"FL", "FR", "FC", "LFE", "BC", "SL", "SR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "BC"}, mapping: map[string]string{"SL": "BL", "SR": "BR"}},
		{layout: "7.1", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"}},
		{layout: "7.1(wide)", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "FLC", "FRC"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "FLC", "FRC"}},
		{layout: "8c", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"}},
		{layout: "5.1.2", channels: []string{"FL", "FR", "FC", "LFE", "SL", "SR", "TFL", "TFR"},
			output:  []string{"FL", "FR", "FC", "LFE", "BL", "BR"},
			mapping: map[string]string{"SL": "BL", "SR": "BR", "TFL": "FL", "TFR": "FR"}},
		{layout: "5.1.2(back)", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "TFL", "TFR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR"}, mapping: map[string]string{"TFL": "FL", "TFR": "FR"}},
		{layout: "5.1.4", channels: []string{"FL", "FR", "FC", "LFE", "SL", "SR", "TFL", "TFR", "TBL", "TBR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR"},
			mapping: map[string]string{"SL": "BL", "SR": "BR", "TFL": "FL", "TFR": "FR", "TBL": "BL",
				"TBR": "BR"}},
		{layout: "7.1.2", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR", "TFL", "TFR"},
			output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"}, mapping: map[string]string{"TFL": "FL",
				"TFR": "FR"}},
		{layout: "7.1.4", channels: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR", "TFL", "TFR", "TBL",
			"TBR"}, output: []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"},
			mapping: map[string]string{"TFL": "FL", "TFR": "FR", "TBL": "BL", "TBR": "BR"}},
	} {
		t.Run(test.layout, func(t *testing.T) {
			plan, policy := offsetAudioPlan(t, test.layout, len(test.channels))
			if int(policy.Channels) != len(test.output) {
				t.Fatalf("policy %+v; want %d output channels", policy, len(test.output))
			}
			for index, channel := range test.channels {
				// A tone at amplitude 0.5 (60 Hz for LFE, 1 kHz otherwise) on this channel only.
				frequency := 1000
				if channel == "LFE" {
					frequency = 60
				}
				levels, _ := encodedLevels(t, ffmpeg, measuring, test.layout, frequency,
					fmt.Sprintf("c%d=4*c0", index), audioTranscodeArguments(plan, "aac"), len(test.output))
				want, wantDB := channel, 0.0
				if renamed, ok := test.mapping[channel]; ok {
					want = renamed
				}
				if heights[channel] {
					wantDB = heightGainDB
				}
				for output, level := range levels {
					name := test.output[output]
					if name == want {
						if got := 20 * math.Log10(level/(0.5/math.Sqrt2)); math.Abs(got-wantDB) > 0.5 {
							t.Fatalf("%s %s: output %s at %.2f dB; want %.2f dB within 0.5 (levels %v)",
								test.layout, channel, name, got, wantDB, levels)
						}
					} else if level > 0.01 {
						t.Fatalf("%s %s: output %s RMS %.4f; the tone leaks there (levels %v)", test.layout,
							channel, name, level, levels)
					}
				}
			}
		})
	}
}

// TestOffsetHeightFoldKeepsUnityAndNeverClips: folding heights
// leaves the bed at unity (a full-scale tone in FC or LFE, and a bed-only
// signal in FL, come out at their level within 0.5 dB), and a full-scale bed
// plus a full-scale height in the same output never exceeds full scale.
func TestOffsetHeightFoldKeepsUnityAndNeverClips(t *testing.T) {
	ffmpeg, measuring := testFFmpeg(t)
	plan, _ := offsetAudioPlan(t, "7.1.4", 12)
	output := []string{"FL", "FR", "FC", "LFE", "BL", "BR", "SL", "SR"}
	for _, test := range []struct {
		name      string
		frequency int
		pan       string // source channels from the sine (amplitude 1/8)
		channel   int    // output channel to check
		amplitude float64
	}{
		{"full-scale FC", 1000, "c2=8*c0", 2, 1},
		{"full-scale LFE", 60, "c3=8*c0", 3, 1},
		{"bed-only FL", 1000, "c0=4*c0", 0, 0.5},
	} {
		levels, _ := encodedLevels(t, ffmpeg, measuring, "7.1.4", test.frequency, test.pan,
			audioTranscodeArguments(plan, "aac"), len(output))
		if got := 20 * math.Log10(levels[test.channel]/(test.amplitude/math.Sqrt2)); math.Abs(got) > 0.5 {
			t.Fatalf("%s: %s at %.2f dB; want unity within 0.5 dB (levels %v)", test.name, output[test.channel],
				got, levels)
		}
	}
	// FL and TFL at full scale, in phase: 1.707 before the limiter. It must
	// come out under full scale and still a sine (crest factor near sqrt 2),
	// not a sine clipped flat at full scale (crest factor near 1.16).
	levels, peaks := encodedLevels(t, ffmpeg, measuring, "7.1.4", 1000, "c0=8*c0|c8=8*c0",
		audioTranscodeArguments(plan, "aac"), len(output))
	if peaks[0] > 1.0 {
		t.Fatalf("full-scale FL plus TFL peaks at %.4f; want at most 1.0", peaks[0])
	}
	if crest := peaks[0] / levels[0]; crest < 1.35 {
		t.Fatalf("full-scale FL plus TFL has crest factor %.3f (peak %.4f, RMS %.4f); it was clipped, not limited",
			crest, peaks[0], levels[0])
	}
}

// encodedLevels encodes a source of the given layout, its channels set by pan
// terms over one sine (amplitude 1/8), through the given audio arguments, and
// returns each output channel's RMS and peak.
func encodedLevels(t *testing.T, ffmpeg, measuring, layout string, frequency int, terms string,
	arguments []string, outputs int) (levels, peaks []float64) {
	t.Helper()
	// "6c" and the like make an unspecified layout.
	source := fmt.Sprintf("sine=f=%d:sample_rate=48000:d=2,pan=%s|%s", frequency, layout, terms)
	// The source goes through a file, as delivery reads one: mov keeps height layouts.
	dir := t.TempDir()
	input := filepath.Join(dir, "source.mov")
	if output, err := exec.Command(ffmpeg, "-v", "error", "-f", "lavfi", "-i", source, "-c:a", "pcm_s16le",
		input).CombinedOutput(); err != nil {
		t.Fatalf("make source: %v %s", err, output)
	}
	encoded := filepath.Join(dir, "encoded.mp4")
	command := append([]string{"-v", "error", "-i", input, "-map", "0:a:0"}, arguments...)
	if output, err := exec.Command(ffmpeg, append(command, encoded)...).CombinedOutput(); err != nil {
		t.Fatalf("encode with %v: %v %s", arguments, err, output)
	}
	raw, err := exec.Command(measuring, "-v", "error", "-i", encoded, "-f", "f32le", "-c:a", "pcm_f32le", "-").Output()
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	samples := make([]float32, len(raw)/4)
	if err := binary.Read(bytes.NewReader(raw), binary.LittleEndian, samples); err != nil {
		t.Fatal(err)
	}
	frames := len(samples) / outputs
	sums := make([]float64, outputs)
	peaks = make([]float64, outputs)
	// Peaks count from the first sample; levels skip the first quarter second
	// (the encoder's priming and ramp).
	start := 12_000
	for frame := range frames {
		for channel := range outputs {
			value := float64(samples[frame*outputs+channel])
			peaks[channel] = max(peaks[channel], math.Abs(value))
			if frame >= start {
				sums[channel] += value * value
			}
		}
	}
	levels = make([]float64, outputs)
	for channel := range levels {
		levels[channel] = math.Sqrt(sums[channel] / float64(max(frames-start, 1)))
	}
	return levels, peaks
}

// TestOffsetAudioWithoutAVerifiedMatrixStartsAtZero: a layout
// without a verified conversion is not guessed at; the session starts at 0.
func TestOffsetAudioWithoutAVerifiedMatrixStartsAtZero(t *testing.T) {
	for _, stream := range []storage.AudioStream{
		{Channels: 7, ChannelLayout: "6.1(front)"},
		{Channels: 8, ChannelLayout: "octagonal"},
		{Channels: 12},
		{Channels: 16, ChannelLayout: "hexadecagonal"},
	} {
		if policy, ok := offsetAudio(stream, 0); ok {
			t.Fatalf("%d channels %q got policy %+v; want none", stream.Channels, stream.ChannelLayout, policy)
		}
	}
	plan, stored := resolveOffsetAudio(t, "ac3", []string{"ac3", "aac"},
		[]storage.AudioStream{{Codec: "ac3", Channels: 8, ChannelLayout: "octagonal"}}, true, 600_000)
	if plan.StartPositionMS != 0 || stored.Audio.Action != transcode.ActionCopy {
		t.Fatalf("start %d, audio %+v; want 0 and copied", plan.StartPositionMS, stored.Audio)
	}
	found := false
	for _, reason := range plan.ReasonCodes {
		found = found || reason == ReasonOffsetAudioLayout
	}
	if !found {
		t.Fatalf("reasons %v; want %s", plan.ReasonCodes, ReasonOffsetAudioLayout)
	}
}
