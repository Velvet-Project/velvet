package scanner

import (
	"context"
	"io"
	"os"
	"time"
)

// Share one in-flight media hash read across scans during playback. Check
// between chunks so a large file already being scanned yields too. Hash
// computation, unchanged files and interactive playback never take the slot.
type scanReadGate struct {
	streaming        func() bool
	pace             cephPacing
	startupRemaining func() time.Duration
	slot             chan struct{}

	// Shared by all Ceph scans and protected by slot. Serializing the
	// reads alone still lets two fast readers saturate the mount.
	burstLeft int
	nextBurst time.Time
}

type gatedHashReader struct {
	io.ReadSeeker
	ctx  context.Context
	gate *scanReadGate
	ceph *cephHashWindow
}

type cephHashWindow struct {
	size, offset, through int64
	advise                func(int64, int64) error
	viewerWaiting         func() bool
	pace                  *cephPacing
}

// Keep at most two chunks outstanding. Shrinking the window cannot recall
// kernel requests, so drain the old window before adding any more.
func (w *cephHashWindow) fill(streaming bool) {
	// Batch the advisory I/O separately from the read rate. Small hints
	// can pay a full remote round trip per MiB on a cold Ceph mount.
	chunk := int64(16 << 20)
	if streaming {
		chunk = 8 << 20
	}
	if w.pace != nil {
		chunk = w.pace.chunk(streaming)
	}
	if w.advise == nil || w.through >= w.size || w.through-w.offset >= chunk {
		return
	}
	n := min(chunk, w.size-w.through)
	if w.advise(w.through, n) != nil {
		w.advise = nil
		return
	}
	w.through += n
}

func (r gatedHashReader) Seek(offset int64, whence int) (int64, error) {
	pos, err := r.ReadSeeker.Seek(offset, whence)
	if err == nil && r.ceph != nil && r.ceph.offset != pos {
		r.ceph.offset, r.ceph.through = pos, pos
	}
	return pos, err
}

func waitForRead(ctx context.Context, delay time.Duration) error {
	if delay > 0 {
		timer := time.NewTimer(delay)
		defer timer.Stop()
		select {
		case <-ctx.Done():
		case <-timer.C:
		}
	}
	return ctx.Err()
}

func (r gatedHashReader) Read(buf []byte) (int, error) {
	g := r.gate
	if g == nil || len(buf) == 0 {
		return r.ReadSeeker.Read(buf)
	}
	var paused bool
	for {
		if r.ceph != nil && !paused && g.startupRemaining != nil {
			if delay := g.startupRemaining(); delay > 0 {
				if err := waitForRead(r.ctx, delay); err != nil {
					return 0, err
				}
				paused = true
			}
		}
		if g.streaming == nil || !g.streaming() {
			return r.read(buf, false)
		}
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case g.slot <- struct{}{}:
		}
		if r.ceph == nil {
			defer func() { <-g.slot }()
			return r.ReadSeeker.Read(buf)
		}
		// Reserve one MiB every 31.25 ms (32 MiB/s total). Slow reads
		// consume their own interval. Idle time earns no extra bursts.
		const burst = 1 << 20
		meter := r.ceph.viewerWaiting == nil || !r.ceph.viewerWaiting()
		if meter && g.burstLeft == 0 {
			if err := waitForRead(r.ctx, time.Until(g.nextBurst)); err != nil {
				<-g.slot
				return 0, err
			}
			g.nextBurst = time.Now().Add(time.Second / 32)
			g.burstLeft = burst
		}
		// A start can arrive while this reader is queued behind another
		// read. Release the shared slot before waiting for the player.
		if !paused && g.startupRemaining != nil && g.startupRemaining() > 0 {
			<-g.slot
			continue
		}
		if meter {
			buf = buf[:min(len(buf), g.burstLeft)]
		}
		n, err := r.read(buf, true)
		if meter {
			g.burstLeft -= n
		}
		<-g.slot
		return n, err
	}
}

func (r gatedHashReader) read(buf []byte, streaming bool) (int, error) {
	if err := r.ctx.Err(); err != nil {
		return 0, err
	}
	if r.ceph == nil {
		return r.ReadSeeker.Read(buf)
	}
	var start time.Time
	if r.ceph.pace != nil {
		start = time.Now()
		r.ceph.pace.beginRead(r.ceph, start)
	}
	r.ceph.fill(streaming)
	n, err := r.ReadSeeker.Read(buf)
	r.ceph.offset += int64(n)
	if r.ceph.pace != nil {
		now := time.Now()
		r.ceph.pace.observe(r.ceph, now, n, now.Sub(start), streaming)
	}
	return n, err
}

// snapshotReader taps only the scanner's single sequential pass. In
// particular, the extra writer cannot bypass the Ceph playback gate.
func (task scanTask) snapshotReader(reader gatedHashReader, info os.FileInfo) (io.ReadSeeker, func(string)) {
	if task.beginSnapshot == nil || reader.ceph == nil || !task.source.VRLibrary || info.Size() < largeCephFile ||
		(task.viewerWaiting != nil && task.viewerWaiting()) {
		return reader, nil
	}
	dst, finish := task.beginSnapshot(info)
	if dst == nil {
		return reader, nil
	}
	return struct {
		io.Reader
		io.Seeker
	}{io.TeeReader(reader, dst), reader}, finish
}
