package scanner

import (
	"context"
	"io"
	"time"
)

// Share one in-flight media hash read across scans during playback. Check
// between chunks so a large file already being scanned yields too. Hash
// computation, unchanged files and interactive playback never take the slot.
type scanReadGate struct {
	streaming        func() bool
	cephFiles        chan struct{}
	startupRemaining func() time.Duration
	slot             chan struct{}
}

type gatedHashReader struct {
	io.ReadSeeker
	ctx  context.Context
	gate *scanReadGate
	ceph bool
}

func (r gatedHashReader) Read(buf []byte) (int, error) {
	g := r.gate
	if r.ceph && g.startupRemaining != nil {
		if delay := g.startupRemaining(); delay > 0 {
			select {
			case <-r.ctx.Done():
				return 0, r.ctx.Err()
			case <-time.After(delay):
			}
		}
	}
	if g != nil && g.streaming != nil && g.streaming() {
		select {
		case <-r.ctx.Done():
			return 0, r.ctx.Err()
		case g.slot <- struct{}{}:
			defer func() { <-g.slot }()
		}
	}
	return r.ReadSeeker.Read(buf)
}
