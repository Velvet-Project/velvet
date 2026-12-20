package extensions

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"sync"
	"time"
)

// This sentinel cannot be an absolute workspace path. Only the trusted parent
// sees the framing. Guests receive one ordinary request and a fresh WASI mount.
const batchWorkspace = "--user-data-burst"
const burstSize = 16

type burstCall struct {
	Documents *documentScope
	Workspace string
	ReadOnly  bool
	Maximum   int64
	Payload   json.RawMessage
}

func serveUserDataBurst(in io.Reader, out io.Writer, invoke func(string, bool, *documentScope, io.Reader, io.Writer, io.Writer) error) error {
	decoder := json.NewDecoder(in)
	for range burstSize {
		var call burstCall
		if err := decoder.Decode(&call); err != nil {
			if errors.Is(err, io.EOF) {
				return nil
			}
			return err
		}
		if call.Maximum < 1 || call.Maximum > 16<<20 {
			return ErrInvalid
		}
		var result bytes.Buffer
		stdout := &limitWriter{writer: &result, remaining: call.Maximum}
		stderr := &limitWriter{writer: io.Discard, remaining: 64 << 10}
		if err := invoke(call.Workspace, call.ReadOnly, call.Documents, bytes.NewReader(append(call.Payload, '\n')), stdout, stderr); err != nil {
			return err
		}
		if err := binary.Write(out, binary.BigEndian, uint32(result.Len())); err != nil {
			return err
		}
		if _, err := result.WriteTo(out); err != nil {
			return err
		}
	}
	return nil
}

// Keep one isolated process for a short burst. The process CPU limit applies
// cumulatively, and the parent enforces a separate deadline for each call.
type burstWorker struct {
	mu     sync.Mutex
	cmd    *exec.Cmd
	input  io.WriteCloser
	output io.ReadCloser
	idle   *time.Timer
	module string
	actor  Actor
	limits Limits
	count  int
}

func (w *burstWorker) close() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.stop()
}

func (w *burstWorker) stop() {
	if w.cmd == nil {
		return
	}
	if w.idle != nil {
		w.idle.Stop()
		w.idle = nil
	}
	_ = w.input.Close()
	_ = w.cmd.Process.Kill()
	_ = w.cmd.Wait()
	w.cmd = nil
	w.input = nil
	w.output = nil
	w.actor = Actor{}
	w.count = 0
}

func (w *burstWorker) start(module, cache string, limits Limits, actor Actor) error {
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	args := append([]string{"extension-worker"}, workerLimitsFor(limits).arguments()...)
	cmd := exec.Command(executable, append(args, module, batchWorkspace, cache)...)
	cmd.Env = []string{}
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	w.cmd, w.input, w.output = cmd, input, output
	w.module, w.limits, w.actor = module, limits, actor
	return nil
}

func (w *burstWorker) run(ctx context.Context, module, workspace, cache string, limits Limits, request Request, readOnly bool) (Response, error) {
	release, err := acquireWorker(ctx)
	if err != nil {
		return Response{}, err
	}
	defer release()
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		return Response{}, err
	}
	if w.idle != nil {
		w.idle.Stop()
		w.idle = nil
	}
	var actor Actor
	if request.Actor != nil {
		actor = *request.Actor
	}
	// Only personal resource calls may share a process. System tasks have
	// different document grants even when they share the same system actor.
	singleUse := request.Kind != "resource" || request.Actor == nil || actor.Role == "system"
	if singleUse || w.module != module || w.limits != limits || w.actor != actor {
		w.stop()
	}
	if w.cmd == nil {
		if err := w.start(module, cache, limits, actor); err != nil {
			return Response{}, err
		}
	}
	process := w.cmd.Process
	cancel := context.AfterFunc(ctx, func() { _ = process.Kill() })
	response, err := w.exchange(workspace, request, readOnly)
	if !cancel() || ctx.Err() != nil {
		err = ctx.Err()
	}
	w.count++
	if singleUse || err != nil || w.count >= burstSize {
		w.stop()
	} else {
		// An expired timer may already be waiting for the mutex when reused.
		var timer *time.Timer
		timer = time.AfterFunc(2*time.Second, func() {
			w.mu.Lock()
			defer w.mu.Unlock()
			if w.idle == timer {
				w.stop()
			}
		})
		w.idle = timer
	}
	if err != nil {
		return Response{}, err
	}
	return response, nil
}

func (w *burstWorker) exchange(workspace string, request Request, readOnly bool) (Response, error) {
	payload, err := json.Marshal(request)
	if err != nil {
		return Response{}, err
	}
	call := burstCall{request.documents, workspace, readOnly, w.limits.MaxResponseBytes, payload}
	if err := json.NewEncoder(w.input).Encode(call); err != nil {
		return Response{}, err
	}
	var size uint32
	if err := binary.Read(w.output, binary.BigEndian, &size); err != nil {
		return Response{}, err
	}
	if int64(size) > call.Maximum {
		return Response{}, ErrInvalid
	}
	data := make([]byte, size)
	if _, err := io.ReadFull(w.output, data); err != nil {
		return Response{}, err
	}
	return decodeWorkerResponse(data, request.RequestID)
}
