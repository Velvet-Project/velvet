package scanner

import (
	"bytes"
	"context"
	"errors"
	"testing"
	"testing/synctest"
	"time"
)

func TestHashReadGateRespondsMidFile(t *testing.T) {
	active := false
	gate := &scanReadGate{streaming: func() bool { return active }, slot: make(chan struct{}, 1)}
	gate.slot <- struct{}{}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := gatedHashReader{bytes.NewReader([]byte("abc")), ctx, gate, false}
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

func TestCephReadYieldsWithoutHoldingSharedSlot(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		gate := &scanReadGate{slot: make(chan struct{}, 1), streaming: func() bool { return true }, startupRemaining: func() time.Duration { return 12 * time.Second }}
		src := bytes.NewReader([]byte("ab"))
		r := gatedHashReader{src, ctx, gate, true}
		done := make(chan error, 1)
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		synctest.Wait()
		if src.Len() != 2 || len(gate.slot) != 0 {
			t.Fatal("read started during priority window")
		}
		local := gatedHashReader{bytes.NewReader([]byte("x")), ctx, gate, false}
		before := time.Now()
		if _, err := local.Read(make([]byte, 1)); err != nil || time.Since(before) != 0 {
			t.Fatal("local read delayed")
		}
		if err := <-done; err != nil || time.Since(before) != 12*time.Second || src.Len() != 1 {
			t.Fatal("hash did not resume at original offset")
		}
		go func() { _, err := r.Read(make([]byte, 1)); done <- err }()
		synctest.Wait()
		cancel()
		if !errors.Is(<-done, context.Canceled) || src.Len() != 1 {
			t.Fatal("canceled read advanced")
		}
	})
}
