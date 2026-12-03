package generatedassets

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/stereopreview"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

var updateGraphTable = flag.Bool("update-graph-table", false, "rewrite testdata/gpu_graph_table.golden")

// graphTableRow is one backend (and FFmpeg build) whose commands the table
// pins.
type graphTableRow struct {
	name        string
	hwaccel     string
	device      string
	build       *hwgraph.Build
	source      hwgraph.Source
	hevcFilters []string
}

func graphTableRows() []graphTableRow {
	flat := hwgraph.Source{Codec: "h264", PixelFormat: "yuv420p", Width: 8192, Height: 4096}
	tenBit := hwgraph.Source{Codec: "hevc", PixelFormat: "yuv420p10le", Width: 8192, Height: 4096}
	// Builds that lack a backend's GPU scaler: its scale moves to the CPU.
	noCUDAScaler := hwgraph.NewBuild([]string{"scale", "hwdownload", "crop"}, []string{"h264_nvenc", "libx264"}, nil)
	noVTScaler := hwgraph.NewBuild([]string{"scale", "hwdownload", "crop"}, []string{"h264_videotoolbox", "libx264"}, nil)
	nppOnly := hwgraph.NewBuild([]string{"scale_npp", "hwdownload"}, []string{"h264_nvenc"}, nil)
	scaleQSVOnly := hwgraph.NewBuild([]string{"scale_qsv", "hwdownload"}, []string{"h264_qsv"}, nil)
	noV4L2Decoder := hwgraph.NewBuild([]string{"scale"}, []string{"h264_v4l2m2m"}, []string{"hevc_v4l2m2m"})
	return []graphTableRow{
		{name: "software", source: flat},
		{name: "nvidia", hwaccel: "cuda", device: "0", source: flat, hevcFilters: []string{"scale_cuda", "scale_npp"}},
		{name: "vaapi", hwaccel: "vaapi", device: "/dev/dri/renderD128", source: flat, hevcFilters: []string{"scale_vaapi"}},
		{name: "qsv", hwaccel: "qsv", device: "/dev/dri/renderD128", source: flat, hevcFilters: []string{"vpp_qsv", "scale_qsv"}},
		{name: "videotoolbox", hwaccel: "videotoolbox", source: flat, hevcFilters: []string{"scale_vt"}},
		{name: "amf", hwaccel: "d3d11va", device: "0", source: flat},
		{name: "v4l2m2m", hwaccel: "v4l2m2m", source: flat},
		{name: "videotoolbox 10-bit HEVC", hwaccel: "videotoolbox", source: tenBit, hevcFilters: []string{"scale_vt"}},
		{name: "nvidia without scale_cuda or scale_npp", hwaccel: "cuda", device: "0", build: &noCUDAScaler, source: flat},
		{name: "nvidia with scale_npp only", hwaccel: "cuda", device: "0", build: &nppOnly, source: flat, hevcFilters: []string{"scale_npp"}},
		{name: "nvidia with scale_npp only, 10-bit HEVC", hwaccel: "cuda", device: "0", build: &nppOnly, source: tenBit, hevcFilters: []string{"scale_npp"}},
		{name: "qsv with scale_qsv only", hwaccel: "qsv", device: "/dev/dri/renderD128", build: &scaleQSVOnly, source: flat, hevcFilters: []string{"scale_qsv"}},
		{name: "videotoolbox without scale_vt", hwaccel: "videotoolbox", build: &noVTScaler, source: flat},
		{name: "v4l2m2m without h264_v4l2m2m", hwaccel: "v4l2m2m", build: &noV4L2Decoder, source: flat},
	}
}

// graphTableCommands is every operation's exact FFmpeg command on row.
func graphTableCommands(t *testing.T, row graphTableRow) map[hwgraph.Operation]string {
	t.Helper()
	generator := ffmpegGenerator{path: "ffmpeg", hwaccel: row.hwaccel, device: row.device, build: row.build,
		source: row.source}
	layout, err := stereopreview.Plan(stereopreview.Source{Width: row.source.Width, Height: row.source.Height,
		Projection: "equirectangular_180", StereoLayout: "side_by_side"}, 480, 90)
	if err != nil {
		t.Fatal(err)
	}
	segments := []int64{0, 30_000}
	commands := map[hwgraph.Operation]string{
		hwgraph.PreviewSegments: strings.Join(segmentedPreviewArgs(generator, "in.mp4", "preview.mp4",
			GenerateThumbnailParams{SegmentStarts: segments, SegmentMS: 750, Width: 320, Height: 180}), " "),
		hwgraph.SpriteTile: strings.Join(spriteFrameArgs(generator, "in.mp4", "tile.jpg", 12.5,
			GenerateThumbnailParams{Width: 160, Height: 90}), " "),
		hwgraph.CoverFrame: strings.Join(frameArgs(generator, "in.mp4", "cover.jpg",
			GenerateThumbnailParams{AssetType: "thumbnail", Width: 640, Height: 360, TimestampMS: 12_500}), " "),
		hwgraph.StereoEyeCrop: strings.Join(stereoPreviewArgs(generator, "in.mp4", "stereo.mp4",
			GenerateThumbnailParams{SegmentStarts: segments, SegmentMS: 750, Stereo: &layout}), " "),
		hwgraph.SeekVideo: strings.Join(seekVideoArgs(generator, "in.mp4", "seek.mp4",
			GenerateThumbnailParams{Width: 480, Height: 480, DurationMS: 60_000, Eye: storage.SeekVideoEyeLeftHalf}), " "),
	}
	phash := generator
	if phash.hwaccel != "" {
		phash.probePath = "ffprobe"
		configured, err := phash.forPHashSource(videoLayout{codec: row.source.Codec, pixelFormat: row.source.PixelFormat,
			profile: map[string]string{"h264": "High", "hevc": "Main 10"}[row.source.Codec], width: 4096, height: 2048})
		if err != nil {
			commands[hwgraph.PHashFrame] = "software executor: " + err.Error()
		} else {
			phash = configured
		}
	}
	if _, set := commands[hwgraph.PHashFrame]; !set {
		commands[hwgraph.PHashFrame] = strings.Join(stashPHashFrameArgs(phash, "in.mp4", 12.5, false, 0), " ")
	}
	for _, operation := range []hwgraph.Operation{hwgraph.PlaybackTranscode, hwgraph.PlaybackEncode} {
		transcode, err := transcodeGraphArgs(generator, "in.mp4", "transcode.mp4", graphWorkload{transcodeSeconds: 2},
			operation)
		if err != nil {
			commands[operation] = "error: " + err.Error()
		} else {
			commands[operation] = strings.Join(transcode, " ")
		}
	}
	return commands
}

// graphTableHEVCCommand pins the arguments of the actual 4K probe.
func graphTableHEVCCommand(row graphTableRow, build *hwgraph.Build, operation hwgraph.Operation) string {
	generator := ffmpegGenerator{path: "ffmpeg", hwaccel: row.hwaccel, device: row.device, build: build,
		source: hwgraph.Source{Codec: transcode.CodecHEVC, PixelFormat: "yuv420p", Width: 4096, Height: 2160}}.
		withOutputCodec(transcode.CodecHEVC)
	work := graphWorkload{transcodeFrames: 60, transcodeBoxW: 4096, transcodeBoxH: 2160, realTime: true, hevcLevel: 51}
	arguments, err := transcodeGraphArgs(generator, "in.mp4", "transcode.mp4", work, operation)
	if err != nil {
		return "error: " + err.Error()
	}
	return strings.Join(arguments, " ")
}

// Per backend and per operation, the exact FFmpeg command and
// filter graph, including the stereo eye crop and the seek video, the
// software fallback, and a missing GPU filter falling back to CPU scaling.
// The table lives in testdata/gpu_graph_table.golden; rewrite it with
// go test ./internal/generatedassets -run TestGPUGraphTable -update-graph-table
// and review the diff.
func TestGPUGraphTable(t *testing.T) {
	var golden strings.Builder
	golden.WriteString("# Backend graph table: the exact FFmpeg command per backend and operation.\n")
	golden.WriteString("# Generated by TestGPUGraphTable; rewrite with -update-graph-table and review the diff.\n")
	for _, row := range graphTableRows() {
		commands := graphTableCommands(t, row)
		backend := hwgraph.ForHWAccel(row.hwaccel)
		hevcBuild := hwgraph.NewBuild(append([]string{"scale", "hwdownload"}, row.hevcFilters...),
			[]string{hwgraph.PlaybackEncoder(backend, transcode.CodecH264), hwgraph.PlaybackEncoder(backend, transcode.CodecHEVC)},
			[]string{"h264_v4l2m2m", "hevc_v4l2m2m"})
		fmt.Fprintf(&golden, "\n## %s\n", row.name)
		for _, operation := range hwgraph.Operations {
			graph := ffmpegGenerator{hwaccel: row.hwaccel, device: row.device, build: row.build, source: row.source}.graph(operation)
			fmt.Fprintf(&golden, "\n%s: decode=%s scale=%s crop=%s encode=%s", operation, graph.Decode, graph.Scale,
				graph.Crop, graph.Encode)
			if graph.Scaler != "" {
				fmt.Fprintf(&golden, " scaler=%s", graph.Scaler)
			}
			fmt.Fprintf(&golden, " encoder=%s\n", graph.Encoder)
			for _, note := range graph.Notes {
				fmt.Fprintf(&golden, "  # %s\n", note)
			}
			fmt.Fprintf(&golden, "  %s\n", commands[operation])
			if operation == hwgraph.PlaybackTranscode || operation == hwgraph.PlaybackEncode {
				fmt.Fprintf(&golden, "  # hevc\n  %s\n", graphTableHEVCCommand(row, &hevcBuild, operation))
			}
			if operation == hwgraph.PlaybackTranscode {
				// Every other encoder mode the probe tries, in order.
				generator := ffmpegGenerator{path: "ffmpeg", hwaccel: row.hwaccel, device: row.device, build: row.build,
					source: row.source}
				modes, encodes := probeEncodeModes(generator, operation)
				for _, mode := range modes[1:] {
					if !encodes {
						break
					}
					arguments, err := transcodeGraphArgs(generator.withEncodeMode(mode.ID), "in.mp4", "transcode.mp4",
						graphWorkload{transcodeSeconds: 2}, operation)
					command := strings.Join(arguments, " ")
					if err != nil {
						command = "error: " + err.Error()
					}
					fmt.Fprintf(&golden, "  # encode mode %s\n  %s\n", mode.ID, command)
				}
			}
		}
	}
	h264Only := hwgraph.NewBuild([]string{"scale_cuda"}, []string{"h264_nvenc"}, nil)
	fmt.Fprintf(&golden, "\n## nvidia without an HEVC encoder\n\nplayback_transcode:\n  # hevc\n  %s\n",
		graphTableHEVCCommand(graphTableRow{hwaccel: "cuda", device: "0"}, &h264Only, hwgraph.PlaybackTranscode))
	path := filepath.Join("testdata", "gpu_graph_table.golden")
	if *updateGraphTable {
		if err := os.MkdirAll("testdata", 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(golden.String()), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run with -update-graph-table to create it): %v", path, err)
	}
	if string(want) != golden.String() {
		t.Fatalf("the GPU graph table changed; rerun with -update-graph-table and review the diff of %s", path)
	}
}

// The properties the golden table must keep, asserted directly
// so a careless rewrite of the golden file cannot drop them.
func TestGPUGraphTableInvariants(t *testing.T) {
	for _, row := range graphTableRows() {
		commands := graphTableCommands(t, row)
		graph := func(operation hwgraph.Operation) hwgraph.Graph {
			return ffmpegGenerator{hwaccel: row.hwaccel, device: row.device, build: row.build, source: row.source}.graph(operation)
		}
		for _, operation := range hwgraph.Operations {
			command := commands[operation]
			resident := graph(operation).Resident()
			// A GPU-resident graph keeps the frames on the device and copies off
			// only the shrunk frame; any other graph never asks for GPU frames,
			// so the CPU filters can read them.
			if resident != strings.Contains(command, "-hwaccel_output_format") && operation != hwgraph.PHashFrame {
				t.Errorf("%s %s: resident=%t but command %q", row.name, operation, resident, command)
			}
			if resident && operation != hwgraph.PlaybackTranscode && !strings.Contains(command, "hwdownload") {
				t.Errorf("%s %s: a resident graph without hwdownload: %q", row.name, operation, command)
			}
			if row.hwaccel == "" && (strings.Contains(command, "-hwaccel") || strings.Contains(command, "hwdownload")) {
				t.Errorf("software %s used the GPU: %q", operation, command)
			}
		}
		// Fingerprints: the GPU only decodes; Stash's CPU scale is the one
		// that shrinks the pHash frame, on every backend.
		phash := commands[hwgraph.PHashFrame]
		if !strings.HasPrefix(phash, "software executor:") {
			if !strings.Contains(phash, "scale=160:-2 -c:v bmp") {
				t.Errorf("%s pHash frame does not end in Stash's CPU scale: %q", row.name, phash)
			}
			for _, scaler := range []string{"scale_cuda", "scale_npp", "scale_vaapi", "vpp_qsv", "scale_qsv", "scale_vt"} {
				if strings.Contains(phash, scaler) {
					t.Errorf("%s pHash frame scales on the GPU (%s): %q", row.name, scaler, phash)
				}
			}
		}
		// A seek video and a stereo preview copy off small frames only, never
		// the 8K source: the crop on the GPU, or after a GPU downscale.
		if graph(hwgraph.SeekVideo).Resident() &&
			!strings.Contains(commands[hwgraph.SeekVideo], "hwdownload,format=") {
			t.Errorf("%s seek video: %q", row.name, commands[hwgraph.SeekVideo])
		}
	}
}
