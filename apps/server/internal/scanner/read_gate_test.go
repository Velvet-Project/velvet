package scanner

import (
	"bytes"
	"context"
	"errors"
	"testing"
)

func TestHashReadGateRespondsMidFile(t *testing.T) {
	active := false
	gate := &scanReadGate{streaming: func() bool { return active }, slot: make(chan struct{}, 1)}
	gate.slot <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := gatedHashReader{bytes.NewReader([]byte("abc")), ctx, gate}
	b := make([]byte, 1)
	if _, err := r.Read(b); err != nil || b[0] != 'a' {
		t.Fatal("idle read blocked")
	}
	active = true
	cancel()
	if _, err := r.Read(b); !errors.Is(err, context.Canceled) {
		t.Fatalf("queued read: %v", err)
	}
	<-gate.slot
	r.ctx = context.Background()
	if _, err := r.Read(b); err != nil || b[0] != 'b' || len(gate.slot) != 0 {
		t.Fatal("lost position or leaked slot")
	}
}
