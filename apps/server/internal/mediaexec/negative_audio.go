package mediaexec

import (
	"context"
	"errors"
	"os/exec"
	"regexp"
	"slices"
	"sync"
	"time"
)

// NegativeAudioDropArgs drop the audio packets timed before 0: the AAC priming
// an encoder adds ahead of a run from the start. With negative timestamps kept
// (-avoid_negative_ts disabled) a fragment's decode time would otherwise be
// written as a huge unsigned number, which strict MP4 readers refuse.
var NegativeAudioDropArgs = []string{"-bsf:a", `noise=drop=lt(pts\,0)`}

var (
	negativeAudioDrop      sync.Map // FFmpeg path -> bool
	noiseDropOption        = regexp.MustCompile(`(?m)^\s*-drop\s`)
	negativeAudioDropProbe = 10 * time.Second
)

// SupportsNegativeAudioDrop reports whether the FFmpeg at path has the noise
// bitstream filter's drop expression (FFmpeg 5.1 and later), which
// NegativeAudioDropArgs need. A definite answer is kept per path.
func SupportsNegativeAudioDrop(ctx context.Context, path string) bool {
	if path == "" {
		return false
	}
	if known, ok := negativeAudioDrop.Load(path); ok {
		return known.(bool)
	}
	ctx, cancel := context.WithTimeout(ctx, negativeAudioDropProbe)
	defer cancel()
	output, err := FFmpeg(ctx, path, "-hide_banner", "-h", "bsf=noise").CombinedOutput()
	var exit *exec.ExitError
	if ctx.Err() != nil || err != nil && !errors.As(err, &exit) {
		// Not run at all, or stopped before it answered: no answer to keep.
		return false
	}
	supported := err == nil && noiseDropOption.Match(output)
	negativeAudioDrop.Store(path, supported)
	return supported
}

// WithoutNegativeAudioDrop is arguments without NegativeAudioDropArgs, for an
// FFmpeg that lacks them.
func WithoutNegativeAudioDrop(arguments []string) []string {
	kept := make([]string, 0, len(arguments))
	for index := 0; index < len(arguments); index++ {
		if index+1 < len(arguments) && slices.Equal(arguments[index:index+2], NegativeAudioDropArgs) {
			index++
			continue
		}
		kept = append(kept, arguments[index])
	}
	return kept
}

// HasNegativeAudioDrop reports whether arguments carry NegativeAudioDropArgs.
func HasNegativeAudioDrop(arguments []string) bool {
	for index := 0; index+1 < len(arguments); index++ {
		if slices.Equal(arguments[index:index+2], NegativeAudioDropArgs) {
			return true
		}
	}
	return false
}
