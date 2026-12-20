package generatedassets

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

func (params GenerateThumbnailParams) previewSegments() []int64 {
	if params.lastSegment == 0 {
		return params.SegmentStarts
	}
	return params.SegmentStarts[params.firstSegment:params.lastSegment]
}

// FFmpeg opens one decoder per preview cut. Bound that combined decoder
// pool by rendering batches sequentially, then remux the same cuts in order.
// Indexes into the full sample list preserve each cut's seek and trim rules.
func (generator ffmpegGenerator) generatePreviewParts(ctx context.Context, input, output string,
	params GenerateThumbnailParams, operation string,
	arguments func(ffmpegGenerator, string, string, GenerateThumbnailParams) []string) error {
	gate := newBackgroundReadGate(ctx, input)
	encode := func(path string, piece GenerateThumbnailParams) error {
		if err := gate.wait(ctx); err != nil {
			return err
		}
		result, err := generator.runWatchedDecode(ctx, "preview decode", operation, true, func(runCtx context.Context) *exec.Cmd {
			return assetFFmpeg(runCtx, generator.path, arguments(generator, input, path, piece)...)
		})
		if err != nil {
			return fmt.Errorf("generate preview: %w (%s)", err, strings.TrimSpace(string(result)))
		}
		return nil
	}
	limit := mediaexec.ThreadLimit(ctx)
	if slots := generator.decodeSlotLimit(operation); slots > 0 && (limit == 0 || slots < limit) {
		// Every cut is a decoder of its own: a device that runs only so many
		// decodes of this source's class at once gets batches
		// that size, each holding the class's slot while it runs.
		limit = slots
	}
	if limit == 0 || len(params.SegmentStarts) <= limit {
		return encode(output, params)
	}
	dir, err := os.MkdirTemp(filepath.Dir(output), "preview-parts-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var manifest strings.Builder
	for first := 0; first < len(params.SegmentStarts); first += limit {
		params.firstSegment = first
		params.lastSegment = min(first+limit, len(params.SegmentStarts))
		name := fmt.Sprintf("part-%d.mp4", first)
		if err := encode(filepath.Join(dir, name), params); err != nil {
			return err
		}
		fmt.Fprintf(&manifest, "file '%s'\n", name)
	}
	list := filepath.Join(dir, "parts.ffconcat")
	if err := os.WriteFile(list, []byte(manifest.String()), 0o600); err != nil {
		return err
	}
	command := assetFFmpeg(ctx, generator.path, "-nostdin", "-v", "error", "-f", "concat", "-safe", "1",
		"-i", list, "-c", "copy", "-movflags", "+faststart", "-f", "mp4", "-y", output)
	if detail, err := combinedOutputKillable(ctx, command); err != nil {
		return fmt.Errorf("join preview parts: %w (%s)", err, strings.TrimSpace(string(detail)))
	}
	return nil
}
