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
	delay := gate.remaining
	if err := gate.wait(ctx); err != nil {
		return err
	}
	encode := func(path string, piece GenerateThumbnailParams) error {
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
	// Re-evaluate at each batch boundary so an ongoing preview cannot
	// reopen several distant cuts together as the startup timer expires.
	if limit == 0 {
		limit = max(1, len(params.SegmentStarts))
	}
	batchSize := func() int {
		if competingPlayback(ctx, delay) != nil {
			return 1
		}
		return limit
	}
	if len(params.SegmentStarts) <= batchSize() {
		return encode(output, params)
	}
	dir, err := os.MkdirTemp(filepath.Dir(output), "preview-parts-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(dir)
	var manifest strings.Builder
	for first := 0; first < len(params.SegmentStarts); {
		if first > 0 {
			if err := gate.wait(ctx); err != nil {
				return err
			}
		}
		params.firstSegment = first
		params.lastSegment = min(first+batchSize(), len(params.SegmentStarts))
		name := fmt.Sprintf("part-%d.mp4", first)
		if err := encode(filepath.Join(dir, name), params); err != nil {
			return err
		}
		first = params.lastSegment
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
