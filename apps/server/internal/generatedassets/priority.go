package generatedassets

import (
	"context"
	"log/slog"
	"os/exec"
	"strconv"
	"sync"

	"github.com/Velvet-Project/velvet-server/internal/mediaexec"
)

// lowestNice is the lowest CPU priority, nice 19.
const lowestNice = 19

// Background asset work runs at the lowest CPU priority by running
// FFmpeg through nice(1): the server forks and execs nice at its own,
// normal, priority, and nice lowers its own priority and execs FFmpeg with
// the arguments and environment unchanged. FFmpeg therefore starts at nice
// 19, and every thread it creates (Linux keeps the nice value per thread and
// a new thread copies its creator's) inherits it. Nothing in the server runs
// at the lowered priority: renicing FFmpeg from the server after it started
// would race the decoder threads FFmpeg starts within milliseconds, and
// lowering a server thread before the fork would hold os/exec's process-wide
// fork lock until a low-priority child had exec'd, delaying every other
// command the server starts, playback included. nice replaces itself with
// FFmpeg, so the process os/exec started is FFmpeg: cancellation and kills
// reach it as before.
//
// When the host also has ionice (util-linux; the server image has both),
// nice execs ionice -c 3 -t, which puts the child in the idle I/O class and
// execs FFmpeg in turn. -t keeps the child running, in the normal class, if
// the kernel refuses the class. The idle class only matters under an I/O
// scheduler that honors it (BFQ); none and mq-deadline, the common defaults
// for SSD and NVMe, ignore it, so there only the CPU priority applies.

// niceTool and ioniceTool find nice and ionice once; "" when the host lacks
// one. Variables so tests can take them away.
var (
	niceTool   = sync.OnceValue(func() string { return findTool("nice") })
	ioniceTool = sync.OnceValue(func() string { return findTool("ionice") })
)

func findTool(name string) string {
	for _, candidate := range []string{name, "/usr/bin/" + name, "/bin/" + name} {
		if path, err := exec.LookPath(candidate); err == nil {
			return path
		}
	}
	return ""
}

// missingNiceWarning logs once that nice is missing.
var missingNiceWarning sync.Once

// frameGrabCommand is the command for one of generator's pHash frame grabs:
// at the lowest priority for a software grab, unless the generator asks for
// normal priority; a hardware (GPU) grab keeps the normal priority.
func (generator ffmpegGenerator) frameGrabCommand(ctx context.Context, arguments []string) *exec.Cmd {
	return priorityCommand(ctx, generator.hwaccel == "" && !generator.normalPriority, generator.path, arguments)
}

// Only the job scheduler marks backlog work. Interactive requests and
// capability probes keep normal priority even with a thread limit. The
// fingerprint path above retains its separate operator setting.
func assetFFmpeg(ctx context.Context, tool string, arguments ...string) *exec.Cmd {
	return priorityCommand(ctx, isBackgroundMedia(ctx), tool, arguments)
}

func priorityCommand(ctx context.Context, lowPriority bool, tool string, arguments []string) *exec.Cmd {
	if !lowPriority {
		return mediaexec.FFmpeg(ctx, tool, arguments...)
	}
	nice := niceTool()
	if nice == "" {
		missingNiceWarning.Do(func() {
			slog.Warn("nice is not installed; background FFmpeg jobs run at normal CPU priority")
		})
		return mediaexec.FFmpeg(ctx, tool, arguments...)
	}
	wrapper := []string{"-n", strconv.Itoa(lowestNice)}
	if ionice := ioniceTool(); ionice != "" {
		wrapper = append(wrapper, ionice, "-c", "3", "-t")
	}
	return exec.CommandContext(ctx, nice, append(append(wrapper, tool), mediaexec.FFmpegArgs(arguments, mediaexec.ThreadLimit(ctx))...)...)
}
