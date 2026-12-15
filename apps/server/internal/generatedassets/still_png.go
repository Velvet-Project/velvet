package generatedassets

import (
	"context"
	"fmt"
)

// A provider studio logo is a stored image, not a video frame:
// its PNG keeps the source's alpha, so white text on a transparent logo is
// not flattened onto white as a JPEG would flatten it. The image is fitted
// inside the box with its aspect ratio, never cropped, and with NoUpscale a
// source smaller than the box keeps its own size. A studio mark
// may first be cut from part of its source, and is padded to a square with
// transparent margins.

// stillPNGArgs is the FFmpeg command of a PNG still. It runs in software:
// decoding a stored image gives no GPU backend any work to take.
func stillPNGArgs(input, output string, params GenerateThumbnailParams) []string {
	width, height := fmt.Sprint(params.Width), fmt.Sprint(params.Height)
	if params.NoUpscale {
		// The box shrinks to the source's own size first; the fit below can
		// then only shrink the image, never enlarge it.
		width, height = fmt.Sprintf("'min(%d,iw)'", params.Width), fmt.Sprintf("'min(%d,ih)'", params.Height)
	}
	filter := fmt.Sprintf("scale=w=%s:h=%s:force_original_aspect_ratio=decrease:flags=lanczos,format=rgba",
		width, height)
	if crop := params.Crop; crop != nil {
		// An emblem cut from a studio logo: the box, as fractions
		// of the source, is cut before the fit, so its own size is what is
		// never enlarged.
		filter = fmt.Sprintf("crop=w='iw*%.6f':h='ih*%.6f':x='iw*%.6f':y='ih*%.6f',", crop.Width, crop.Height,
			crop.X, crop.Y) + filter
	}
	if params.Square {
		// A studio mark is square: the fitted image is padded with
		// transparent margins, centered, never cropped further.
		filter += ",pad=w='max(iw,ih)':h='max(iw,ih)':x='(ow-iw)/2':y='(oh-ih)/2':color=black@0"
	}
	return []string{"-nostdin", "-v", "error", "-i", input, "-frames:v", "1", "-vf", filter,
		"-c:v", "png", "-f", "image2", "-update", "1", "-y", output}
}

func (generator ffmpegGenerator) generateStillPNG(ctx context.Context, input, output string,
	params GenerateThumbnailParams) error {
	command := assetFFmpeg(ctx, generator.path, stillPNGArgs(input, output, params)...)
	if detail, err := combinedOutputKillable(ctx, command); err != nil {
		return fmt.Errorf("encode PNG still: %w: %s", err, truncateDetail(string(detail), 512))
	}
	return nil
}
