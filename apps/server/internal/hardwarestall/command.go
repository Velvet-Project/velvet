package hardwarestall

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os/exec"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

// KillGrace is how long a killed FFmpeg has to exit and close its output
// before its caller stops waiting for it. A variable so tests can shorten
// it.
var KillGrace = 5 * time.Second

// ErrAbandoned marks an FFmpeg that did not exit after it was killed.
var ErrAbandoned = errors.New("FFmpeg did not exit after it was killed")

// abandoned are the FFmpeg processes, by pid, that did not exit after they
// were killed. Process-wide: a process blocked in the kernel outlives the
// job or session and the service that started it.
var abandoned = struct {
	sync.Mutex
	since map[int]time.Time
}{since: make(map[int]time.Time)}

// AbandonedStatus lists the killed FFmpeg processes still running, or ""
// when there are none.
func AbandonedStatus() string {
	abandoned.Lock()
	defer abandoned.Unlock()
	if len(abandoned.since) == 0 {
		return ""
	}
	pids := make([]int, 0, len(abandoned.since))
	for pid := range abandoned.since {
		pids = append(pids, pid)
	}
	slices.Sort(pids)
	described := make([]string, len(pids))
	for index, pid := range pids {
		described[index] = fmt.Sprintf("pid %d since %s", pid, abandoned.since[pid].UTC().Format(time.RFC3339))
	}
	return fmt.Sprintf("Killed FFmpeg still running (%s): a decode blocked in the kernel keeps counting as io stall "+
		"time until it ends, and only a GPU reset or reboot ends it.", strings.Join(described, ", "))
}

// Command is a started FFmpeg whose exit is awaited in the background, so
// that a process that cannot be killed never holds its caller.
type Command struct {
	pid  int
	path string
	// exited is closed after err is set, once Wait returns.
	exited chan struct{}
	err    error

	// killDelivered records that the context's end killed the running
	// process. It is final once exited is closed: exec's Wait returns only
	// after it has either canceled the process or seen it exit first.
	killDelivered atomic.Bool

	mu        sync.Mutex
	done      bool
	abandoned bool
}

// Start starts command, made with exec.CommandContext, with WaitDelay set:
// a grace period after its context ends the output pipes are closed, in
// case a child of FFmpeg still holds them, and the process is killed again.
// onExit, when set, runs once the process has exited.
func Start(command *exec.Cmd, onExit func()) (*Command, error) {
	run := NewCommand(0, command.Path)
	command.WaitDelay = KillGrace
	if command.Cancel != nil {
		command.Cancel = func() error {
			err := command.Process.Kill()
			if err == nil {
				run.killDelivered.Store(true)
			}
			return err
		}
	}
	if err := command.Start(); err != nil {
		return nil, err
	}
	run.pid = command.Process.Pid
	go func() {
		err := command.Wait()
		if onExit != nil {
			onExit()
		}
		run.Finish(err)
	}()
	return run, nil
}

// NewCommand is a Command for a process pid that its creator waits for and
// reports with Finish. Start uses it; tests use it to stand for a process
// that never exits.
func NewCommand(pid int, path string) *Command {
	return &Command{pid: pid, path: path, exited: make(chan struct{})}
}

// Pid is the process id.
func (run *Command) Pid() int { return run.pid }

// Exited is closed once the process has exited.
func (run *Command) Exited() <-chan struct{} { return run.exited }

// Finish records the process's exit. An abandoned process leaves the
// operator's status, and its exit is logged.
func (run *Command) Finish(err error) {
	run.mu.Lock()
	run.err, run.done = err, true
	wasAbandoned := run.abandoned
	run.mu.Unlock()
	close(run.exited)
	if !wasAbandoned {
		return
	}
	abandoned.Lock()
	since := abandoned.since[run.pid]
	delete(abandoned.since, run.pid)
	abandoned.Unlock()
	slog.Warn("killed FFmpeg finally exited", "pid", run.pid, "path", run.path,
		"after", time.Since(since).Round(time.Second).String())
}

// Wait waits for the process, and once ctx ends at most twice KillGrace:
// WaitDelay has killed it again and closed its pipes by then, so a process
// still running is blocked beyond any signal (an uninterruptible kernel
// wait). Such a process is abandoned: it stays listed in AbandonedStatus
// until it exits, and keeps charging io stall time while it runs. killed
// reports whether ctx's end killed the running process, whichever of its
// exit and ctx's end this wait saw first. Once ctx ends the caller must
// treat the outcome as ctx's, not read the output.
func (run *Command) Wait(ctx context.Context) (err error, killed bool) {
	select {
	case <-run.exited:
		return run.err, run.killDelivered.Load()
	case <-ctx.Done():
	}
	timer := time.NewTimer(2 * KillGrace)
	defer timer.Stop()
	select {
	case <-run.exited:
		return run.err, run.killDelivered.Load()
	case <-timer.C:
	}
	run.mu.Lock()
	if run.done {
		run.mu.Unlock()
		<-run.exited
		return run.err, run.killDelivered.Load()
	}
	if run.pid == 0 {
		run.mu.Unlock()
		slog.Warn("remote FFmpeg run did not finish after cancellation", "path", run.path)
		return fmt.Errorf("%w: %w", ErrAbandoned, context.Cause(ctx)), true
	}
	run.abandoned = true
	abandoned.Lock()
	abandoned.since[run.pid] = time.Now()
	abandoned.Unlock()
	run.mu.Unlock()
	slog.Warn("FFmpeg did not exit after it was killed; no longer waiting for it", "pid", run.pid, "path", run.path)
	return fmt.Errorf("%w (pid %d): %w", ErrAbandoned, run.pid, context.Cause(ctx)), true
}
