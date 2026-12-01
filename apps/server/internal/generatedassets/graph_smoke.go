package generatedassets

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
)

// SmokeConfig is one hardware smoke run: every operation's graph on
// every sensed device of this host, and on software, timed.
type SmokeConfig struct {
	FFmpegPath, FFprobePath string
	// Input is the source to run on; empty makes a synthetic side-by-side
	// H.264 clip of SyntheticSize and SyntheticSeconds.
	Input            string
	SyntheticSize    string
	SyntheticSeconds int
	// Stereo plans a stereo preview of Input as side-by-side VR180; a
	// synthetic clip is always stereo.
	Stereo bool
	// Devices limits the run to these devices; software always runs.
	Devices []hwgraph.DeviceSelector
	// Scratch holds the synthetic clip and outputs; empty is the temp dir.
	Scratch string
}

// SmokeResult is one operation on one device.
type SmokeResult struct {
	Backend, Device, Operation  string
	Decode, Scale, Crop, Encode string
	Scaler                      string
	// EncodeMode is the hardware encoder mode a GPU encode passed in, tried
	// in the playback probe's order (hwgraph.EncodeModes); "" when the
	// operation does not encode on the GPU or no mode passed.
	EncodeMode string
	Duration   time.Duration
	// Error is the failure, "" when the operation produced its output (and,
	// for a pHash, the hardware value equalled software's). A GPU encode
	// that passed in no mode names each mode's failure.
	Error string
}

// SmokeChoice is the background path the server's own measurement chooses
// for one operation on one device and this source (graph_speed.go).
type SmokeChoice struct {
	Backend, Device, Operation, SourceClass string
	Hardware, Software                      time.Duration
	HardwareFailed                          bool
	GPU                                     bool
	Reason                                  string
}

// SmokeSource describes what the smoke run decoded.
type SmokeSource struct {
	Path, Codec, PixelFormat, Profile string
	Width, Height                     int
	DurationMS                        int64
	Stereo                            bool
	// PHash is the software (Stash) pHash every hardware value must equal.
	PHash string
}

// RunGraphSmoke runs every operation (preview segments, sprite tiles, a
// cover frame, stereo eye crops, the seek video, the whole Stash pHash and a
// playback transcode) through the same builders the jobs and playback use,
// once per sensed device and once in software, and times each. A hardware
// pHash fails unless its value equals the software reference.
func RunGraphSmoke(ctx context.Context, config SmokeConfig) (SmokeSource, []SmokeResult, error) {
	source, results, _, err := RunGraphSmokeWithChoices(ctx, config)
	return source, results, err
}

// RunGraphSmokeWithChoices is RunGraphSmoke and, per hardware device and
// background operation, the choice the server's own speed measurement makes
// on this source: the same short job-shaped runs and the same rule a
// background job uses.
func RunGraphSmokeWithChoices(ctx context.Context, config SmokeConfig) (SmokeSource, []SmokeResult, []SmokeChoice, error) {
	scratch := config.Scratch
	if scratch == "" {
		scratch = os.TempDir()
	}
	directory, err := os.MkdirTemp(scratch, "velvet-gpu-smoke-")
	if err != nil {
		return SmokeSource{}, nil, nil, err
	}
	defer os.RemoveAll(directory)
	work, source, err := smokeWorkload(ctx, config, directory)
	if err != nil {
		return SmokeSource{}, nil, nil, err
	}

	planner := newFFmpegPlanner(config.FFmpegPath, config.FFprobePath)
	devices, err := planner.SensedDevices(ctx)
	if err != nil {
		return source, nil, nil, fmt.Errorf("sense hardware devices: %w", err)
	}
	build, _ := planner.GraphBuild()
	generators := []ffmpegGenerator{{path: config.FFmpegPath, probePath: config.FFprobePath, normalPriority: true}}
	for _, device := range devices {
		backend := hwgraph.Backend(device.Backend)
		if !hwgraph.Allowed(config.Devices, backend, device.RuntimeSelector) {
			continue
		}
		generators = append(generators, ffmpegGenerator{path: config.FFmpegPath, probePath: config.FFprobePath,
			hwaccel: hwgraph.HWAccel(backend), device: device.RuntimeSelector, build: &build, normalPriority: true})
	}
	// The software pHash is the reference every hardware pHash must equal;
	// it is computed once, outside any device's timing.
	reference, err := generators[0].sampleStashVideoPHash(ctx, work.input,
		stashPHashSource{layout: work.layout, duration: float64(work.durationMS) / 1000})
	if err != nil {
		return source, nil, nil, fmt.Errorf("software pHash reference: %w", err)
	}
	work.phashReference = &reference
	source.PHash = fmt.Sprintf("%016x", reference)
	var results []SmokeResult
	for _, generator := range generators {
		generator = generator.withSourceLayout(work.layout)
		playbackMode := "" // the mode playback's transcode passed in, for the CPU-decode graph
		for _, operation := range hwgraph.Operations {
			if operation == hwgraph.StereoEyeCrop && work.stereo == nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				return source, results, nil, err
			}
			graph := generator.graph(operation)
			result := SmokeResult{Backend: string(graph.Backend), Device: generator.device, Operation: string(operation),
				Decode: string(graph.Decode), Scale: string(graph.Scale), Crop: string(graph.Crop),
				Encode: string(graph.Encode), Scaler: graph.Scaler}
			output, err := os.MkdirTemp(directory, "run-")
			if err != nil {
				return source, results, nil, err
			}
			// A GPU encode is tried in each encoder mode, as the playback
			// probe tries it, until one passes; the CPU-decode graph runs in
			// the mode that passed, as its probe does.
			modes, encodes := probeEncodeModes(generator, operation)
			base := generator
			if operation == hwgraph.PlaybackEncode {
				base = generator.withEncodeMode(playbackMode)
			}
			var runErr error
			var refused []string
			for _, mode := range modes {
				run := base
				if encodes {
					run = base.withEncodeMode(mode.ID)
				}
				startedAt := time.Now()
				runErr = runGraphOperation(ctx, run, operation, work, output)
				result.Duration = time.Since(startedAt)
				if runErr == nil {
					if encodes {
						result.EncodeMode = mode.ID
						if operation == hwgraph.PlaybackTranscode {
							playbackMode = mode.ID
						}
					}
					break
				}
				if !encodes {
					break
				}
				refused = append(refused, mode.ID+": "+truncateDetail(runErr.Error(), 200))
				if !modeCanCause(graphProbeReason(runErr)) {
					break
				}
			}
			if runErr != nil {
				result.Error = truncateDetail(runErr.Error(), 300)
				if errors.Is(runErr, errHardwareUnsupported) {
					result.Error = "source not supported by this decoder: " + result.Error
				}
				if len(refused) > 1 {
					result.Error = "no encoder mode passed: " + strings.Join(refused, "; ")
				}
			}
			_ = os.RemoveAll(output)
			results = append(results, result)
		}
	}
	// The background choice, measured as a job measures it.
	prober := newGraphProber(config.FFmpegPath, config.FFprobePath, directory)
	defer prober.close()
	stash := stashPHashSource{layout: work.layout, duration: float64(source.DurationMS) / 1000}
	class := sourceClass(work.layout)
	var choices []SmokeChoice
	for _, generator := range generators[1:] {
		for _, operation := range []hwgraph.Operation{hwgraph.PreviewSegments, hwgraph.SpriteTile, hwgraph.StereoEyeCrop,
			hwgraph.SeekVideo} { // a pHash always decodes on the CPU
			if operation == hwgraph.StereoEyeCrop && work.stereo == nil {
				continue
			}
			if err := ctx.Err(); err != nil {
				return source, results, choices, err
			}
			key := string(operation) + "\x00" + generator.hwaccel + "\x00" + generator.device
			speed, known := prober.measure(ctx, key, class, generator, operation,
				speedWorkload(work.input, stash, GenerateThumbnailParams{SegmentMS: 750, Stereo: work.stereo}))
			var measured *GraphSpeed
			if known {
				measured = &speed
			}
			choice := chooseBackground(measured, !known)
			choices = append(choices, SmokeChoice{Backend: string(hwgraph.ForHWAccel(generator.hwaccel)),
				Device: generator.device, Operation: string(operation), SourceClass: class, Hardware: speed.Hardware,
				Software: speed.Software, HardwareFailed: speed.HardwareFailed, GPU: choice.GPU, Reason: choice.Reason})
		}
	}
	return source, results, choices, nil
}

// smokeWorkload is the smoke run's source and samples.
func smokeWorkload(ctx context.Context, config SmokeConfig, directory string) (graphWorkload, SmokeSource, error) {
	input, stereo := config.Input, config.Stereo
	if input == "" {
		size, seconds := config.SyntheticSize, config.SyntheticSeconds
		if size == "" {
			size = "3840x1920"
		}
		if seconds < 4 {
			seconds = 20
		}
		input, stereo = filepath.Join(directory, "synthetic.mp4"), true
		if _, err := syntheticWorkload(ctx, config.FFmpegPath, input, size, seconds*25, false); err != nil {
			return graphWorkload{}, SmokeSource{}, err
		}
	}
	probed, err := probeStashPHashSource(ctx, config.FFprobePath, input)
	if err != nil {
		return graphWorkload{}, SmokeSource{}, fmt.Errorf("probe %s: %w", input, err)
	}
	durationMS := int64(probed.duration * 1000)
	if durationMS < 2_000 {
		return graphWorkload{}, SmokeSource{}, errors.New("the smoke source must be at least 2 s long")
	}
	work := graphWorkload{input: input, layout: probed.layout, durationMS: durationMS, segmentMS: 750,
		transcodeSeconds: min(4, float64(durationMS)/1000-0.5), fullPHash: true}
	for index := int64(0); index < 4; index++ {
		work.segments = append(work.segments, durationMS*(2*index+1)/8)
	}
	for index := int64(0); index < 9; index++ {
		work.tiles = append(work.tiles, float64(durationMS*index/9)/1000)
	}
	if stereo {
		layout, err := stereopreview.Plan(stereopreview.Source{Width: int64(probed.layout.width),
			Height: int64(probed.layout.height), Projection: "equirectangular_180", StereoLayout: "side_by_side"},
			stereopreview.DefaultEyeSize, stereopreview.DefaultCropDegrees)
		if err != nil {
			return graphWorkload{}, SmokeSource{}, fmt.Errorf("plan the stereo preview: %w", err)
		}
		work.stereo = &layout
	}
	return work, SmokeSource{Path: input, Codec: probed.layout.codec, PixelFormat: probed.layout.pixelFormat,
		Profile: probed.layout.profile, Width: probed.layout.width, Height: probed.layout.height,
		DurationMS: durationMS, Stereo: stereo}, nil
}
